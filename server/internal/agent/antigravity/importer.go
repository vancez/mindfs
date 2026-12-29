package antigravity

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	types "mindfs/server/internal/agent/types"
)

var (
	_ types.StreamingExternalSessionImporter = (*Importer)(nil)
	_ types.ForkPointResolver                = (*Importer)(nil)
)

type ImporterOptions struct {
	AgentName string
	Command   string
	Args      []string
	Env       map[string]string
	Runtime   *Runtime
}

type Importer struct {
	agentName string
	command   string
	args      []string
	env       map[string]string
	runtime   *Runtime
}

func NewImporter(opts ImporterOptions) *Importer {
	name := strings.TrimSpace(opts.AgentName)
	if name == "" {
		name = "antigravity"
	}
	return &Importer{
		agentName: name,
		command:   strings.TrimSpace(opts.Command),
		args:      append([]string(nil), opts.Args...),
		env:       cloneStringMap(opts.Env),
		runtime:   opts.Runtime,
	}
}

func (i *Importer) AgentName() string {
	return i.agentName
}

func (i *Importer) ensureClient(ctx context.Context) (*Client, func(), error) {
	if i.runtime != nil {
		inst, err := i.runtime.EnsureInstance(ctx, OpenOptions{
			AgentName: i.agentName,
			Command:   i.command,
			Args:      i.args,
			Env:       i.env,
		})
		if err != nil {
			return nil, func() {}, err
		}
		return inst.client, func() {}, nil
	}
	rt := NewRuntime(ctx)
	inst, err := rt.EnsureInstance(ctx, OpenOptions{
		AgentName: i.agentName,
		Command:   i.command,
		Args:      i.args,
		Env:       i.env,
	})
	if err != nil {
		rt.CloseAll()
		return nil, func() {}, err
	}
	return inst.client, rt.CloseAll, nil
}

func (i *Importer) ListExternalSessions(ctx context.Context, in types.ListExternalSessionsInput) (types.ListExternalSessionsResult, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}
	items := make([]types.ExternalSessionSummary, 0, limit)
	err := i.ScanExternalSessions(ctx, in, func(item types.ExternalSessionSummary) (bool, error) {
		items = append(items, item)
		return len(items) < limit, nil
	})
	if err != nil {
		return types.ListExternalSessionsResult{}, err
	}
	return types.ListExternalSessionsResult{Items: items}, nil
}

func (i *Importer) ScanExternalSessions(ctx context.Context, in types.ListExternalSessionsInput, visit types.ExternalSessionVisitFunc) error {
	client, cleanup, err := i.ensureClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	summaries, err := client.GetAllCascadeTrajectories(ctx)
	if err != nil {
		return err
	}

	wantRoot := normalizeComparablePath(in.RootPath)
	type candidate struct {
		summary types.ExternalSessionSummary
	}
	list := make([]candidate, 0, len(summaries))

	for cid, s := range summaries {
		if strings.TrimSpace(cid) == "" {
			continue
		}
		if s.TrajectoryMetadata != nil && strings.TrimSpace(s.TrajectoryMetadata.ParentConversationID) != "" {
			continue
		}
		if isSideQuestionSummary(s) {
			continue
		}
		if s.Annotations != nil && s.Annotations.Archived {
			continue
		}
		cwd := extractSummaryWorkspacePath(s)
		if wantRoot != "" && !strings.EqualFold(normalizeComparablePath(cwd), wantRoot) {
			continue
		}
		updatedAt := parseTimestamp(firstNonEmpty(s.LastModifiedTime, s.CreatedTime))
		if !in.BeforeTime.IsZero() && !updatedAt.IsZero() && !updatedAt.Before(in.BeforeTime) {
			continue
		}
		if !in.AfterTime.IsZero() && !updatedAt.IsZero() && !updatedAt.After(in.AfterTime) {
			continue
		}
		title := ""
		if s.Annotations != nil {
			title = strings.TrimSpace(s.Annotations.Title)
		}
		if title == "" {
			title = strings.TrimSpace(s.Summary)
		}
		list = append(list, candidate{
			summary: types.ExternalSessionSummary{
				Agent:          i.agentName,
				AgentSessionID: cid,
				Cwd:            cwd,
				Title:          title,
				FirstUserText:  title,
				UpdatedAt:      updatedAt,
			},
		})
	}

	sort.Slice(list, func(a, b int) bool {
		return list[a].summary.UpdatedAt.After(list[b].summary.UpdatedAt)
	})

	for _, item := range list {
		cont, err := visit(item.summary)
		if err != nil {
			return err
		}
		if !cont {
			return nil
		}
	}
	return nil
}

func (i *Importer) ImportExternalSession(ctx context.Context, in types.ImportExternalSessionInput) (types.ImportedExternalSession, error) {
	cid := strings.TrimPrefix(strings.TrimSpace(in.AgentSessionID), "claude-subagent:")
	cid = strings.TrimSpace(cid)
	if cid == "" {
		return types.ImportedExternalSession{}, errors.New("agent session id required")
	}
	client, cleanup, err := i.ensureClient(ctx)
	if err != nil {
		return types.ImportedExternalSession{}, err
	}
	defer cleanup()

	_ = client.LoadTrajectory(ctx, cid)
	traj, err := client.GetCascadeTrajectory(ctx, cid)
	if err != nil {
		return types.ImportedExternalSession{}, err
	}

	cwd := ""
	if len(traj.Trajectory.WorkspaceUris) > 0 {
		cwd = FileURIToPath(traj.Trajectory.WorkspaceUris[0])
	}
	title := ""
	if traj.Trajectory.Annotations != nil {
		title = strings.TrimSpace(traj.Trajectory.Annotations.Title)
	}
	if title == "" {
		title = strings.TrimSpace(traj.Trajectory.Summary)
	}

	cursor := trajectoryCursor(cid, traj.Trajectory.Steps)
	unchanged := !in.AfterTimestamp.IsZero() && cursorMatches(in.Cursor, cursor)

	var (
		exchanges    []types.ImportedExchange
		subagentRefs []dispatchedSubagent
	)
	if unchanged {
		subagentRefs = extractDispatchedSubagents(traj.Trajectory.Steps)
	} else if !in.AfterTimestamp.IsZero() {
		startIdx := 0
		if strings.TrimSpace(in.Cursor.SourcePath) == cursor.SourcePath && in.Cursor.Offset > 0 && int(in.Cursor.Offset) <= len(traj.Trajectory.Steps) {
			startIdx = int(in.Cursor.Offset)
		}
		exchanges, subagentRefs = convertStepsToImportedExchangesAfter(traj.Trajectory.Steps, startIdx, in.AfterTimestamp)
	} else {
		exchanges, subagentRefs = convertStepsToImportedExchanges(traj.Trajectory.Steps)
	}

	var subagents []types.ImportedSubagentSession
	visited := map[string]bool{cid: true}
	var collectSubagents func(parentID string, refs []dispatchedSubagent)
	collectSubagents = func(parentID string, refs []dispatchedSubagent) {
		for _, ref := range refs {
			if ref.ConversationID == "" || visited[ref.ConversationID] {
				continue
			}
			visited[ref.ConversationID] = true
			childTraj, cerr := client.GetCascadeTrajectory(ctx, ref.ConversationID)
			if cerr != nil || childTraj == nil {
				continue
			}
			childCursor := trajectoryCursor(ref.ConversationID, childTraj.Trajectory.Steps)
			childUnchanged := false
			if in.LookupCursor != nil {
				if prevCursor, lerr := in.LookupCursor(ref.ConversationID); lerr == nil && cursorMatches(prevCursor, childCursor) {
					childUnchanged = true
				}
			}
			var (
				childExchanges []types.ImportedExchange
				grandRefs      []dispatchedSubagent
			)
			if childUnchanged {
				grandRefs = extractDispatchedSubagents(childTraj.Trajectory.Steps)
			} else {
				childExchanges, grandRefs = convertSubagentStepsToImportedExchanges(childTraj.Trajectory.Steps, parentID)
				if len(childExchanges) == 0 && ref.InitialPrompt != "" {
					childExchanges = append(childExchanges, types.ImportedExchange{
						Role:    "user",
						Content: ref.InitialPrompt,
					})
				}
			}
			parentAgentID := parentID
			if parentAgentID == cid {
				parentAgentID = ""
			}
			subagents = append(subagents, types.ImportedSubagentSession{
				AgentSessionID:       ref.ConversationID,
				ParentAgentSessionID: parentAgentID,
				ParentToolCallID:     ref.CallID,
				Title:                firstNonEmpty(ref.Role, ref.TypeName),
				Exchanges:            childExchanges,
				Cursor:               childCursor,
				Unchanged:            childUnchanged,
			})
			if len(grandRefs) > 0 {
				collectSubagents(ref.ConversationID, grandRefs)
			}
		}
	}
	collectSubagents(cid, subagentRefs)

	return types.ImportedExternalSession{
		Agent:          i.agentName,
		AgentSessionID: cid,
		Cwd:            cwd,
		Title:          title,
		Exchanges:      exchanges,
		Subagents:      subagents,
		Cursor:         cursor,
	}, nil
}

// ResolveForkPointByAgentTurnIndex maps MindFS's 1-based agent turn index to the
// corresponding step index in the Antigravity trajectory for ForkConversation.
func (i *Importer) ResolveForkPointByAgentTurnIndex(ctx context.Context, in types.ResolveForkPointInput) (types.ResolveForkPointOutput, error) {
	cid := strings.TrimSpace(in.AgentSessionID)
	if cid == "" {
		return types.ResolveForkPointOutput{}, errors.New("agent session id required")
	}
	if in.AgentTurnIndex <= 0 {
		return types.ResolveForkPointOutput{}, fmt.Errorf("invalid agent turn index: %d", in.AgentTurnIndex)
	}
	client, cleanup, err := i.ensureClient(ctx)
	if err != nil {
		return types.ResolveForkPointOutput{}, err
	}
	defer cleanup()

	_ = client.LoadTrajectory(ctx, cid)
	traj, err := client.GetCascadeTrajectory(ctx, cid)
	if err != nil {
		return types.ResolveForkPointOutput{}, err
	}

	stepIdx, err := resolveStepIndexForTurn(traj.Trajectory.Steps, in.AgentTurnIndex)
	if err != nil {
		return types.ResolveForkPointOutput{}, err
	}
	return types.ResolveForkPointOutput{
		Kind:                 types.ForkPointAntigravityStep,
		AgentSessionID:       cid,
		AntigravityStepIndex: stepIdx,
	}, nil
}

// resolveStepIndexForTurn returns the inclusive end step index of the Nth (1-based)
// completed user/agent turn in steps. Consecutive USER_INPUT steps without an
// intervening agent response or tool step are coalesced into a single turn so
// turn numbering matches imported native turns. Out-of-range or still-running
// turns return an error rather than clamping to the trajectory tail.
func resolveStepIndexForTurn(steps []TrajectoryStep, turnIndex int) (int, error) {
	if turnIndex <= 0 {
		return 0, fmt.Errorf("invalid turn index %d: %w", turnIndex, types.ErrForkPointTurnUnavailable)
	}
	if len(steps) == 0 {
		return 0, fmt.Errorf("trajectory has no steps: %w", types.ErrForkPointTurnUnavailable)
	}
	type turnSpan struct {
		startIdx int
		endIdx   int
		hasAgent bool
	}
	var turns []turnSpan
	for idx, step := range steps {
		if step.Type == "CORTEX_STEP_TYPE_USER_INPUT" {
			if len(turns) == 0 || turns[len(turns)-1].hasAgent {
				if len(turns) > 0 {
					turns[len(turns)-1].endIdx = idx - 1
				}
				turns = append(turns, turnSpan{startIdx: idx})
			}
			continue
		}
		if len(turns) > 0 && isAntigravityAgentResponseStep(step, idx) {
			turns[len(turns)-1].hasAgent = true
		}
	}
	if len(turns) == 0 {
		return 0, fmt.Errorf("agent turn index %d out of range: trajectory has no user turns: %w", turnIndex, types.ErrForkPointTurnUnavailable)
	}
	turns[len(turns)-1].endIdx = len(steps) - 1
	if turnIndex > len(turns) {
		return 0, fmt.Errorf("agent turn index %d out of range (have %d): %w", turnIndex, len(turns), types.ErrForkPointTurnUnavailable)
	}
	span := turns[turnIndex-1]
	if !span.hasAgent || span.endIdx <= span.startIdx {
		return 0, fmt.Errorf("agent turn %d has no completed response steps: %w", turnIndex, types.ErrForkPointTurnUnavailable)
	}
	if turnIndex == len(turns) {
		// Final turn in the trajectory: verify it is not actively running.
		// Steps in WAITING (e.g. ask_question / auto-approve) remain forkable.
		for idx := span.startIdx; idx <= span.endIdx; idx++ {
			if isActiveInProgressStepStatus(steps[idx].Status) {
				return 0, fmt.Errorf("agent turn %d is still in progress (step %d status %s): %w", turnIndex, idx, strings.TrimSpace(steps[idx].Status), types.ErrForkPointTurnUnavailable)
			}
		}
	}
	return span.endIdx, nil
}

func isAntigravityAgentResponseStep(step TrajectoryStep, idx int) bool {
	switch step.Type {
	case "CORTEX_STEP_TYPE_PLANNER_RESPONSE":
		if step.PlannerResponse == nil || isActiveInProgressStepStatus(step.Status) {
			return true
		}
		return strings.TrimSpace(firstNonEmpty(step.PlannerResponse.ModifiedResponse, step.PlannerResponse.Response)) != ""
	case "CORTEX_STEP_TYPE_NOTIFY_USER":
		return step.NotifyUser == nil || strings.TrimSpace(step.NotifyUser.NotificationContent) != ""
	case "CORTEX_STEP_TYPE_INVOKE_SUBAGENT":
		return step.InvokeSubagent == nil || len(step.InvokeSubagent.Results) > 0
	case "CORTEX_STEP_TYPE_SYSTEM_MESSAGE", "CORTEX_STEP_TYPE_USER_INPUT":
		return false
	default:
		_, ok := buildToolCallFromStep(step, idx)
		return ok
	}
}

func isActiveInProgressStepStatus(status string) bool {
	switch strings.TrimSpace(status) {
	case "CORTEX_STEP_STATUS_RUNNING", "CORTEX_STEP_STATUS_PENDING", "CORTEX_STEP_STATUS_GENERATING":
		return true
	default:
		return false
	}
}

func convertStepsToImportedExchanges(steps []TrajectoryStep) ([]types.ImportedExchange, []dispatchedSubagent) {
	return convertStepsToImportedExchangesAfter(steps, 0, time.Time{})
}

func convertStepsToImportedExchangesAfter(steps []TrajectoryStep, startIdx int, after time.Time) ([]types.ImportedExchange, []dispatchedSubagent) {
	return convertStepsToImportedExchangesWithParent(steps, startIdx, after, "")
}

// convertSubagentStepsToImportedExchanges converts a child conversation
// transcript. Messages pushed to a reused subagent arrive as SYSTEM_MESSAGE
// steps whose sender is the parent conversation; surface them as user prompts
// so imported child sessions show the reused conversation.
func convertSubagentStepsToImportedExchanges(steps []TrajectoryStep, parentConversationID string) ([]types.ImportedExchange, []dispatchedSubagent) {
	return convertStepsToImportedExchangesWithParent(steps, 0, time.Time{}, strings.TrimSpace(parentConversationID))
}

func convertStepsToImportedExchangesWithParent(steps []TrajectoryStep, startIdx int, after time.Time, parentConversationID string) ([]types.ImportedExchange, []dispatchedSubagent) {
	if startIdx < 0 {
		startIdx = 0
	}
	var exchanges []types.ImportedExchange
	var subagents []dispatchedSubagent

	var currentAssistant *types.ImportedExchange
	var assistantText strings.Builder
	flushAssistant := func() {
		if currentAssistant == nil {
			return
		}
		currentAssistant.Content = strings.TrimSpace(assistantText.String())
		if currentAssistant.Content != "" || len(currentAssistant.Aux) > 0 {
			exchanges = append(exchanges, *currentAssistant)
		}
		currentAssistant = nil
		assistantText.Reset()
	}
	ensureAssistant := func(ts time.Time) {
		if currentAssistant == nil {
			currentAssistant = &types.ImportedExchange{
				Role:      "agent",
				Timestamp: ts,
			}
		} else if !ts.IsZero() && (currentAssistant.Timestamp.IsZero() || ts.After(currentAssistant.Timestamp)) {
			currentAssistant.Timestamp = ts
		}
	}

	for idx, step := range steps {
		ts := parseTimestamp(firstNonEmpty(step.Metadata.CompletedAt, step.Metadata.CreatedAt))
		includeInExchanges := idx >= startIdx && (after.IsZero() || (!ts.IsZero() && ts.After(after)))

		switch step.Type {
		case "CORTEX_STEP_TYPE_USER_INPUT":
			if !includeInExchanges {
				continue
			}
			flushAssistant()
			if text := extractUserInputText(step); text != "" {
				exchanges = append(exchanges, types.ImportedExchange{
					Role:      "user",
					Content:   text,
					Timestamp: ts,
				})
			}

		case "CORTEX_STEP_TYPE_SYSTEM_MESSAGE":
			if !includeInExchanges || parentConversationID == "" {
				continue
			}
			sender, text := parseParentSystemMessage(step.Content)
			if sender == "" || !strings.EqualFold(sender, parentConversationID) || text == "" {
				continue
			}
			flushAssistant()
			if n := len(exchanges); n > 0 && exchanges[n-1].Role == "user" && strings.TrimSpace(exchanges[n-1].Content) == text {
				continue
			}
			exchanges = append(exchanges, types.ImportedExchange{
				Role:      "user",
				Content:   text,
				Timestamp: ts,
			})

		case "CORTEX_STEP_TYPE_PLANNER_RESPONSE":
			if !includeInExchanges {
				continue
			}
			if step.PlannerResponse != nil {
				if text := strings.TrimSpace(firstNonEmpty(step.PlannerResponse.ModifiedResponse, step.PlannerResponse.Response)); text != "" {
					ensureAssistant(ts)
					if assistantText.Len() > 0 {
						assistantText.WriteString("\n\n")
					}
					assistantText.WriteString(text)
				}
			}

		case "CORTEX_STEP_TYPE_NOTIFY_USER":
			if !includeInExchanges {
				continue
			}
			if step.NotifyUser != nil && strings.TrimSpace(step.NotifyUser.NotificationContent) != "" {
				ensureAssistant(ts)
				if assistantText.Len() > 0 {
					assistantText.WriteString("\n\n")
				}
				assistantText.WriteString(strings.TrimSpace(step.NotifyUser.NotificationContent))
			}

		case "CORTEX_STEP_TYPE_INVOKE_SUBAGENT":
			if step.InvokeSubagent != nil {
				for i, r := range step.InvokeSubagent.Results {
					cid := strings.TrimSpace(r.ConversationID)
					if cid == "" {
						continue
					}
					var typeName, role, prompt, tier string
					if i < len(step.InvokeSubagent.Subagents) {
						sp := step.InvokeSubagent.Subagents[i]
						typeName = strings.TrimSpace(sp.TypeName)
						role = strings.TrimSpace(sp.Role)
						prompt = strings.TrimSpace(sp.InitialPrompt)
						tier = strings.TrimSpace(sp.ModelTier)
					}
					callID := fmt.Sprintf("subagent-%s", cid)
					title := firstNonEmpty(role, typeName, "Subagent")
					subagents = append(subagents, dispatchedSubagent{
						CallID:         callID,
						ConversationID: cid,
						TypeName:       firstNonEmpty(typeName, "subagent"),
						Role:           title,
						InitialPrompt:  prompt,
						ModelTier:      tier,
					})
					if includeInExchanges {
						ensureAssistant(ts)
						tc := types.ToolCall{
							CallID:  callID,
							Title:   title,
							Status:  "completed",
							Kind:    types.ToolKindTask,
							RawType: "claude_task",
						}
						line := countLines(assistantText.String())
						currentAssistant.Aux = append(currentAssistant.Aux, types.ImportedExchangeAux{
							Line:     line,
							ToolCall: &tc,
						})
					}
				}
			}

		default:
			if !includeInExchanges {
				continue
			}
			if tc, ok := buildToolCallFromStep(step, idx); ok {
				ensureAssistant(ts)
				line := countLines(assistantText.String())
				tcCopy := tc
				currentAssistant.Aux = append(currentAssistant.Aux, types.ImportedExchangeAux{
					Line:     line,
					ToolCall: &tcCopy,
				})
			}
		}
	}
	flushAssistant()
	return exchanges, subagents
}

func trajectoryCursor(cid string, steps []TrajectoryStep) types.ExternalSessionCursor {
	var latest time.Time
	for _, step := range steps {
		ts := parseTimestamp(firstNonEmpty(step.Metadata.CompletedAt, step.Metadata.CreatedAt))
		if !ts.IsZero() && ts.After(latest) {
			latest = ts
		}
	}
	return types.ExternalSessionCursor{
		SourcePath:      "antigravity:" + strings.TrimSpace(cid),
		Offset:          int64(len(steps)),
		ModTimeUnixNano: latest.UnixNano(),
	}
}

func cursorMatches(prev, next types.ExternalSessionCursor) bool {
	if prev.Offset <= 0 || next.Offset <= 0 {
		return false
	}
	return strings.TrimSpace(prev.SourcePath) == strings.TrimSpace(next.SourcePath) &&
		prev.Offset == next.Offset &&
		prev.ModTimeUnixNano == next.ModTimeUnixNano
}

func extractDispatchedSubagents(steps []TrajectoryStep) []dispatchedSubagent {
	var subagents []dispatchedSubagent
	for _, step := range steps {
		if step.Type != "CORTEX_STEP_TYPE_INVOKE_SUBAGENT" || step.InvokeSubagent == nil {
			continue
		}
		for i, r := range step.InvokeSubagent.Results {
			cid := strings.TrimSpace(r.ConversationID)
			if cid == "" {
				continue
			}
			var typeName, role, prompt, tier string
			if i < len(step.InvokeSubagent.Subagents) {
				sp := step.InvokeSubagent.Subagents[i]
				typeName = strings.TrimSpace(sp.TypeName)
				role = strings.TrimSpace(sp.Role)
				prompt = strings.TrimSpace(sp.InitialPrompt)
				tier = strings.TrimSpace(sp.ModelTier)
			}
			subagents = append(subagents, dispatchedSubagent{
				CallID:         fmt.Sprintf("subagent-%s", cid),
				ConversationID: cid,
				TypeName:       firstNonEmpty(typeName, "subagent"),
				Role:           firstNonEmpty(role, typeName, "Subagent"),
				InitialPrompt:  prompt,
				ModelTier:      tier,
			})
		}
	}
	return subagents
}

func isSideQuestionSummary(s CascadeTrajectorySummary) bool {
	if strings.EqualFold(strings.TrimSpace(s.TrajectoryType), "CORTEX_TRAJECTORY_TYPE_SIDE_QUESTION") {
		return true
	}
	if s.TrajectoryMetadata != nil && strings.EqualFold(strings.TrimSpace(s.TrajectoryMetadata.TrajectoryType), "CORTEX_TRAJECTORY_TYPE_SIDE_QUESTION") {
		return true
	}
	return false
}

func extractSummaryWorkspacePath(s CascadeTrajectorySummary) string {
	for _, uri := range s.WorkspaceUris {
		if p := FileURIToPath(uri); p != "" {
			return p
		}
	}
	for _, ws := range s.Workspaces {
		if p := FileURIToPath(ws.WorkspaceFolderAbsoluteURI); p != "" {
			return p
		}
	}
	return ""
}

func parseTimestamp(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t
		}
	}
	return time.Time{}
}

func normalizeComparablePath(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	candidate := filepath.Clean(trimmed)
	if resolved, err := filepath.EvalSymlinks(candidate); err == nil && strings.TrimSpace(resolved) != "" {
		candidate = resolved
	}
	if abs, err := filepath.Abs(candidate); err == nil && abs != "" {
		candidate = abs
	}
	return filepath.Clean(candidate)
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

// parseParentSystemMessage extracts the sender conversation id and message
// text from an antigravity SYSTEM_MESSAGE step. Reused subagents receive their
// follow-up prompt as a "[Message] ... sender=<parent> ... content=<text>"
// block, so the child transcript carries the prompt as a system step rather
// than USER_INPUT.
func parseParentSystemMessage(content string) (sender, message string) {
	idx := strings.Index(content, "[Message]")
	if idx < 0 {
		return "", ""
	}
	line := strings.TrimSpace(content[idx+len("[Message]"):])
	if end := strings.Index(line, "</SYSTEM_MESSAGE>"); end >= 0 {
		line = strings.TrimSpace(line[:end])
	}
	senderIdx := strings.Index(line, "sender=")
	contentIdx := strings.Index(line, " content=")
	if senderIdx < 0 || contentIdx < 0 || contentIdx <= senderIdx {
		return "", ""
	}
	senderField := line[senderIdx+len("sender=") : contentIdx]
	sender = strings.TrimSpace(senderField)
	if space := strings.IndexAny(sender, " \t\r\n"); space >= 0 {
		sender = sender[:space]
	}
	message = strings.TrimSpace(line[contentIdx+len(" content="):])
	return strings.TrimSpace(sender), message
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
