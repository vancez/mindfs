package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/commandexec"
	"mindfs/server/internal/e2ee"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/githubimport"
	"mindfs/server/internal/gitview"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/notify"
	"mindfs/server/internal/notifyscript"
	"mindfs/server/internal/preferences"
	"mindfs/server/internal/relay"
	"mindfs/server/internal/scheduled"
	"mindfs/server/internal/session"
	"mindfs/server/internal/svnview"
	"mindfs/server/internal/update"
	"mindfs/server/internal/webpush"
)

type RootContext struct {
	Root    fs.RootInfo
	Session *session.Manager
	Watcher *fs.SharedFileWatcher
	closed  bool
}

type AppContext struct {
	Dirs      *fs.Registry
	Agents    *agent.Pool
	Prober    *agent.Prober
	Relay     *relay.Manager
	RelayTips *relay.TipsService
	Update    *update.Service
	GitHub    *githubimport.Service
	E2EE      *e2ee.Manager
	WebPush   *webpush.Service
	Notify    *notifyscript.Service
	Prefs     *preferences.Store
	Scheduled *scheduled.Service
	Kanban    *kanban.Service

	// ReloadAgentConfig re-reads agents.json (including any extra/hosted agent
	// config) and returns the effective agent configuration. Optional.
	ReloadAgentConfig func(ctx context.Context) (agent.Config, error)

	mu                       sync.RWMutex
	sessionWorktreeMu        sync.Mutex
	roots                    map[string]*RootContext // root id -> root context
	fileChangeListeners      []func(fs.FileChangeEvent)
	fileChangeBatchListeners []func(fs.FileChangeBatchEvent)
	relatedFileListeners     []func(fs.RelatedFileEvent)
	streamHub                *StreamHub
	candidateRegistry        *usecase.CandidateRegistry
	externalImporters        map[string]agenttypes.ExternalSessionImporter
}

func (s *AppContext) GetRootContext(rootID string) (*RootContext, error) {
	if rootID == "" {
		return nil, errors.New("root id required")
	}
	if s.Dirs == nil {
		return nil, errors.New("registry not configured")
	}
	root, ok := s.Dirs.Get(rootID)
	if !ok {
		return nil, errors.New("root not found")
	}
	if root.ID == "" {
		return nil, errors.New("invalid root")
	}
	exists, err := managedRootExists(root)
	if err != nil {
		return nil, err
	}
	if !exists {
		s.removeMissingRoot(root)
		return nil, errors.New("root not found")
	}

	s.mu.RLock()
	if ctx, ok := s.roots[root.ID]; ok && !ctx.closed && ctx.Root.RootPath == root.RootPath {
		s.mu.RUnlock()
		return ctx, nil
	}
	s.mu.RUnlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.Dirs.Get(root.ID)
	if !ok || current.RootPath != root.RootPath {
		return nil, errors.New("root not found")
	}
	if s.roots == nil {
		s.roots = make(map[string]*RootContext)
	}
	if ctx, ok := s.roots[current.ID]; ok && !ctx.closed && ctx.Root.RootPath == current.RootPath {
		return ctx, nil
	}
	ctx := &RootContext{Root: current}
	s.roots[current.ID] = ctx
	return ctx, nil
}

func (s *AppContext) GetRoot(rootID string) (fs.RootInfo, error) {
	rootCtx, err := s.GetRootContext(rootID)
	if err != nil {
		return fs.RootInfo{}, err
	}
	return rootCtx.Root, nil
}

func (s *AppContext) GetSessionManager(rootID string) (*session.Manager, error) {
	rootCtx, err := s.GetRootContext(rootID)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if rootCtx.closed || s.roots[rootCtx.Root.ID] != rootCtx {
		return nil, errors.New("root not found")
	}
	if rootCtx.Session != nil {
		return rootCtx.Session, nil
	}
	mgr := session.NewManager(rootCtx.Root)
	rootCtx.Session = mgr

	return mgr, nil
}

func (s *AppContext) GetKanbanService() (*kanban.Service, error) {
	if s == nil {
		return nil, errors.New("app context required")
	}
	s.mu.RLock()
	service := s.Kanban
	s.mu.RUnlock()
	if service == nil {
		return nil, errors.New("kanban service not configured")
	}
	return service, nil
}

func (s *AppContext) CreateTaskWorktree(ctx context.Context, rootID, name, branchMode, branch string) (kanban.WorktreeInfo, error) {
	root, err := s.GetRoot(rootID)
	if err != nil {
		return kanban.WorktreeInfo{}, err
	}
	branchMode = strings.TrimSpace(branchMode)
	if branchMode == "" {
		branchMode = "new"
	}
	parentPath := filepath.Join(root.RootPath, ".worktree")
	if err := os.MkdirAll(parentPath, 0o755); err != nil {
		return kanban.WorktreeInfo{}, err
	}
	if err := ensureTaskWorktreeExcluded(root.RootPath); err != nil {
		log.Printf("[kanban] worktree.exclude.error root=%s err=%v", root.RootPath, err)
	}
	uc := &usecase.Service{Registry: s}
	out, err := uc.CreateGitWorktree(ctx, usecase.CreateGitWorktreeInput{
		RootID:     rootID,
		ParentPath: parentPath,
		Name:       name,
		BranchMode: branchMode,
		Branch:     branch,
		Register:   false,
	})
	if err != nil {
		return kanban.WorktreeInfo{}, err
	}
	return kanban.WorktreeInfo{RootID: rootID, Path: out.Dir.RootPath}, nil
}

func (s *AppContext) CreateSessionWorktree(ctx context.Context, rootID, branchMode, branch string) (kanban.WorktreeInfo, error) {
	root, err := s.GetRoot(rootID)
	if err != nil {
		return kanban.WorktreeInfo{}, err
	}
	s.sessionWorktreeMu.Lock()
	defer s.sessionWorktreeMu.Unlock()

	names := make([]string, 0, 16)
	worktreeParent := filepath.Join(root.RootPath, ".worktree")
	if entries, readErr := os.ReadDir(worktreeParent); readErr == nil {
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
	} else if !os.IsNotExist(readErr) {
		return kanban.WorktreeInfo{}, readErr
	}
	branches, err := gitview.ListBranches(ctx, root.RootPath)
	if err != nil {
		return kanban.WorktreeInfo{}, err
	}
	for _, item := range branches.Branches {
		names = append(names, item.Name)
	}
	name := nextSessionWorktreeName(time.Now(), names)
	return s.CreateTaskWorktree(ctx, rootID, name, branchMode, branch)
}

func nextSessionWorktreeName(now time.Time, existingNames []string) string {
	prefix := "session-" + now.Format("0102") + "-"
	maxSequence := 0
	for _, name := range existingNames {
		name = strings.TrimSpace(name)
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		suffix := strings.TrimPrefix(name, prefix)
		sequence, err := strconv.Atoi(suffix)
		if err == nil && sequence > maxSequence {
			maxSequence = sequence
		}
	}
	return fmt.Sprintf("%s%02d", prefix, maxSequence+1)
}

func ensureTaskWorktreeExcluded(rootPath string) error {
	gitDir := filepath.Join(rootPath, ".git")
	if info, err := os.Stat(gitDir); err != nil || !info.IsDir() {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	gitInfoDir := filepath.Join(gitDir, "info")
	if err := os.MkdirAll(gitInfoDir, 0o755); err != nil {
		return err
	}
	excludePath := filepath.Join(gitInfoDir, "exclude")
	const entry = "/.worktree/"
	if data, err := os.ReadFile(excludePath); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.TrimSpace(line) == entry {
				return nil
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	file, err := os.OpenFile(excludePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	if stat, err := file.Stat(); err == nil && stat.Size() > 0 {
		if _, err := file.WriteString("\n"); err != nil {
			return err
		}
	}
	_, err = file.WriteString(entry + "\n")
	return err
}

func (s *AppContext) recordSessionWorktree(ctx context.Context, rootID, sessionKey, runtimeRootPath, fallbackBranch string) (*session.Session, bool) {
	runtimeRootPath = strings.TrimSpace(runtimeRootPath)
	if runtimeRootPath == "" || strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" {
		return nil, false
	}
	manager, err := s.GetSessionManager(rootID)
	if err != nil {
		return nil, false
	}
	branch := strings.TrimSpace(fallbackBranch)
	head := ""
	if root, rootErr := s.GetRoot(rootID); rootErr == nil {
		if match, ok := resolveRelatedWorktree(ctx, root, runtimeRootPath); ok {
			if strings.TrimSpace(match.Branch) != "" {
				branch = strings.TrimSpace(match.Branch)
			}
			head = strings.TrimSpace(match.Head)
		}
	}
	added, err := manager.RecordRelatedWorktree(ctx, sessionKey, rootID, runtimeRootPath, branch, head)
	if err != nil || !added {
		return nil, false
	}
	updated, getErr := manager.Get(ctx, sessionKey, 0)
	if getErr != nil {
		return nil, false
	}
	return updated, updated != nil
}

func (s *AppContext) EnsureAgentSession(ctx context.Context, exec kanban.AgentStageExecution) (string, error) {
	if strings.TrimSpace(exec.RootID) == "" {
		return "", errors.New("root_id required")
	}
	uc := &usecase.Service{Registry: s}
	reusable := func(key string) bool {
		if strings.TrimSpace(key) == "" {
			return false
		}
		existing, err := uc.GetSession(ctx, usecase.GetSessionInput{RootID: exec.RootID, Key: key})
		return err == nil && existing != nil
	}
	reuseExisting := func(key string) string {
		trimmed := strings.TrimSpace(key)
		if updated, added := s.recordSessionWorktree(ctx, exec.RootID, trimmed, exec.RuntimeRootPath, exec.Task.WorktreeBranch); added {
			s.BroadcastSessionMetaUpdated(exec.RootID, updated)
		}
		return trimmed
	}
	if reusable(exec.Run.SessionKey) && exec.Stage.SessionReusePolicy != kanban.SessionReuseAlwaysNew {
		return reuseExisting(exec.Run.SessionKey), nil
	}
	switch strings.TrimSpace(exec.Stage.SessionReusePolicy) {
	case kanban.SessionReuseTaskMain, "":
		if reusable(exec.Task.MainSessionKey) {
			return reuseExisting(exec.Task.MainSessionKey), nil
		}
	case kanban.SessionReuseSameStage:
		if reusable(exec.Run.SessionKey) {
			return reuseExisting(exec.Run.SessionKey), nil
		}
	}
	name := strings.TrimSpace(exec.Task.TaskTemplateName)
	number := "#" + strconv.Itoa(exec.Task.TaskNumber)
	if exec.Task.TaskNumber > 0 {
		if name == "" {
			name = number
		} else {
			name = name + " / " + number
		}
	}
	if strings.TrimSpace(name) == "" {
		name = usecase.BuildFallbackSessionName(exec.Prompt)
	}
	created, err := uc.CreateSession(ctx, usecase.CreateSessionInput{
		RootID: exec.RootID,
		Input: session.CreateInput{
			Type:     session.TypeChat,
			Agent:    exec.Stage.Agent,
			Model:    exec.Stage.Model,
			PlanMode: exec.Stage.PlanMode,
			Name:     name,
			TaskID:   exec.Task.ID,
		},
	})
	if err != nil {
		return "", err
	}
	if updated, added := s.recordSessionWorktree(ctx, exec.RootID, created.Key, exec.RuntimeRootPath, exec.Task.WorktreeBranch); added {
		created = updated
	}
	s.BroadcastSessionMetaUpdated(exec.RootID, created)
	return created.Key, nil
}

func (s *AppContext) RunAgentStage(ctx context.Context, exec kanban.AgentStageExecution) error {
	if strings.TrimSpace(exec.RootID) == "" {
		return errors.New("root_id required")
	}
	if strings.TrimSpace(exec.Run.SessionKey) == "" {
		return errors.New("session_key required")
	}
	if strings.TrimSpace(exec.Prompt) == "" {
		return errors.New("agent prompt required")
	}
	uc := &usecase.Service{Registry: s}
	sessionKey := strings.TrimSpace(exec.Run.SessionKey)
	sessionName := s.sessionTitle(exec.RootID, sessionKey)
	updateTracker := newTurnUpdateTracker()
	planMode := exec.Stage.PlanMode
	userTimestamp := time.Now().UTC()
	err := uc.SendMessage(ctx, usecase.SendMessageInput{
		RootID:          exec.RootID,
		RuntimeRootPath: exec.RuntimeRootPath,
		Key:             sessionKey,
		Agent:           exec.Stage.Agent,
		Model:           exec.Stage.Model,
		Mode:            exec.Stage.Mode,
		Effort:          exec.Stage.Effort,
		FastService:     normalizeFastServiceValue(exec.Stage.FastService),
		PlanMode:        &planMode,
		Content:         exec.Prompt,
		UserTimestamp:   userTimestamp,
		OnStart: func(start usecase.MessageStart) {
			s.BroadcastSessionUserMessageAt(exec.RootID, sessionKey, session.TypeChat, sessionName, exec.Stage.Agent, start.Model, start.Mode, start.Effort, start.FastService, planMode, exec.Prompt, userTimestamp, nil, start.BaseExchangeSeq)
		},
		OnUpdate: func(update agenttypes.Event) {
			updateTracker.Begin()
			defer updateTracker.End()
			s.BroadcastSessionUpdate(exec.RootID, sessionKey, update)
		},
		OnBackgroundTasks: func(tasks []agenttypes.BackgroundTask) {
			s.BroadcastSessionBackgroundTasks(exec.RootID, sessionKey, tasks)
		},
		OnOutOfTurnStart: func(start usecase.OutOfTurnStart) {
			s.ClearTaskAuxFlagsForSession(exec.RootID, sessionKey)
			hub := s.GetSessionStreamHub()
			hub.SetPendingReplyAt(exec.RootID, sessionKey, start.SessionTitle, start.BaseExchangeSeq)
			hub.BroadcastSessionPending(exec.RootID, sessionKey, true)
		},
		OnOutOfTurnUpdate: func(update agenttypes.Event) {
			s.BroadcastOutOfTurnUpdate(exec.RootID, sessionKey, update)
		},
		OnOutOfTurnDone: func(err error) {
			if err != nil {
				s.BroadcastSessionError(exec.RootID, sessionKey, err.Error())
			}
			s.BroadcastSessionDone(exec.RootID, sessionKey, "")
		},
		OnOutOfTurnSilentDone: func() {
			s.BroadcastSessionDoneSilent(exec.RootID, sessionKey, "")
		},
		OnOutOfTurnSubSessionCreate: func(created *session.Session) {
			if created != nil {
				hub := s.GetSessionStreamHub()
				hub.SetPendingReply(exec.RootID, created.Key, created.Name)
				hub.BroadcastSessionPending(exec.RootID, created.Key, true)
			}
			s.BroadcastSessionMetaUpdated(exec.RootID, created)
		},
		OnOutOfTurnSubSessionUpdate: func(sessionKey string, update agenttypes.Event) {
			hub := s.GetSessionStreamHub()
			if update.Type == agenttypes.EventTypeTurnStart {
				if hub.EnsurePendingReply(exec.RootID, sessionKey, "") {
					hub.BroadcastSessionPending(exec.RootID, sessionKey, true)
				}
				return
			}
			if updateToEvent(update) == nil {
				return
			}
			if update.Type != agenttypes.EventTypeMessageDone && update.Type != agenttypes.EventTypeContextUpdate {
				if hub.EnsurePendingReply(exec.RootID, sessionKey, "") {
					hub.BroadcastSessionPending(exec.RootID, sessionKey, true)
				}
			}
			s.BroadcastSessionUpdate(exec.RootID, sessionKey, update)
			if update.Type == agenttypes.EventTypeMessageDone {
				s.BroadcastSubSessionDone(exec.RootID, sessionKey)
			}
		},
		DeferOutOfTurnStart: true,
		OnAgentDefaultsChanged: func(agentName string) {
			s.BroadcastAgentStatusChanged(agentName)
		},
		OnSubSessionCreated: func(created *session.Session) {
			if created != nil {
				hub := s.GetSessionStreamHub()
				hub.SetPendingReply(exec.RootID, created.Key, created.Name)
				hub.BroadcastSessionPending(exec.RootID, created.Key, true)
			}
			s.BroadcastSessionMetaUpdated(exec.RootID, created)
		},
		OnSubSessionUpdate: func(sessionKey string, update agenttypes.Event) {
			updateTracker.Begin()
			defer updateTracker.End()
			hub := s.GetSessionStreamHub()
			if update.Type == agenttypes.EventTypeTurnStart {
				if hub.EnsurePendingReply(exec.RootID, sessionKey, "") {
					hub.BroadcastSessionPending(exec.RootID, sessionKey, true)
				}
				return
			}
			if updateToEvent(update) == nil {
				return
			}
			if update.Type != agenttypes.EventTypeMessageDone && update.Type != agenttypes.EventTypeContextUpdate {
				if hub.EnsurePendingReply(exec.RootID, sessionKey, "") {
					hub.BroadcastSessionPending(exec.RootID, sessionKey, true)
				}
			}
			s.BroadcastSessionUpdate(exec.RootID, sessionKey, update)
			if update.Type == agenttypes.EventTypeMessageDone {
				s.BroadcastSubSessionDone(exec.RootID, sessionKey)
			}
		},
	})
	if err != nil {
		s.BroadcastSessionError(exec.RootID, sessionKey, err.Error())
	}
	if ok := updateTracker.WaitIdle(ctx, sessionDoneSettleWindow, sessionDoneMaxWait); !ok {
		log.Printf("[kanban] session.done.wait_timeout root=%s session=%s task=%s", exec.RootID, sessionKey, exec.Task.ID)
	}
	s.BroadcastSessionDone(exec.RootID, sessionKey, "")
	usecase.StartOutOfTurnObserver(sessionKey)
	return err
}

func (s *AppContext) TaskUpdated(rootID string, detail kanban.TaskDetail) {
	s.GetSessionStreamHub().BroadcastAll(WSResponse{
		Type: "task.updated",
		Payload: map[string]any{
			"root_id": rootID,
			"task":    detail.Task,
			"detail":  detail,
		},
	})
}

func (s *AppContext) GetFileWatcher(rootID string, manager *session.Manager) (*fs.SharedFileWatcher, error) {
	rootCtx, err := s.GetRootContext(rootID)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if rootCtx.closed || s.roots[rootCtx.Root.ID] != rootCtx {
		return nil, errors.New("root not found")
	}
	if rootCtx.Watcher != nil {
		return rootCtx.Watcher, nil
	}
	watcher, err := fs.NewSharedFileWatcher(rootCtx.Root, manager, resolveRelatedWorktree)
	if err != nil {
		return nil, err
	}
	watcher.SetOnFileChange(s.emitFileChange)
	watcher.SetOnFileChangeBatch(s.emitFileChangeBatch)
	watcher.SetOnRelatedFile(s.emitRelatedFile)
	rootCtx.Watcher = watcher
	return watcher, nil
}

func resolveRelatedWorktree(ctx context.Context, root fs.RootInfo, filePath string) (fs.RelatedWorktreeMatch, bool) {
	cleanPath := cleanToolFilePath(filePath)
	if cleanPath == "" {
		return fs.RelatedWorktreeMatch{}, false
	}
	if !filepath.IsAbs(cleanPath) {
		cleanPath = filepath.Join(root.RootPath, cleanPath)
	}
	cleanPath = filepath.Clean(cleanPath)
	if hasGitMetadataAncestor(cleanPath) {
		if worktrees, err := gitview.ListWorktrees(ctx, root.RootPath); err == nil {
			var best fs.RelatedWorktreeMatch
			bestPathLen := -1
			for _, item := range worktrees.Items {
				if !pathInsideDir(cleanPath, item.Path) {
					continue
				}
				candidate := fs.RelatedWorktreeMatch{
					Path:    item.Path,
					Branch:  item.Branch,
					Head:    item.Head,
					Current: item.Current,
				}
				pathLen := len(filepath.Clean(item.Path))
				if pathLen > bestPathLen {
					best = candidate
					bestPathLen = pathLen
				}
			}
			if bestPathLen >= 0 {
				return best, true
			}
		}
		if repo, err := gitview.ResolveRepositoryForPath(ctx, cleanPath); err == nil && strings.TrimSpace(repo.Path) != "" {
			return fs.RelatedWorktreeMatch{
				Path:    filepath.Clean(repo.Path),
				Head:    strings.TrimSpace(repo.Head),
				Current: pathInsideDir(cleanPath, root.RootPath),
			}, true
		}
	}
	if revision, ok := svnview.FileRevision(ctx, root.RootPath, cleanPath); ok {
		return fs.RelatedWorktreeMatch{
			Path:     filepath.Clean(root.RootPath),
			Head:     strings.TrimSpace(revision),
			Current:  true,
			RepoKind: "svn",
		}, true
	}
	return fs.RelatedWorktreeMatch{}, false
}

func cleanToolFilePath(path string) string {
	path = strings.TrimSpace(strings.SplitN(path, "#", 2)[0])
	if path == "" {
		return ""
	}
	return filepath.Clean(path)
}

func hasGitMetadataAncestor(path string) bool {
	path = filepath.Clean(strings.TrimSpace(path))
	if path == "" {
		return false
	}
	start := path
	if stat, err := os.Stat(path); err != nil || !stat.IsDir() {
		start = filepath.Dir(path)
	}
	for {
		if _, err := os.Stat(filepath.Join(start, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(start)
		if parent == start {
			return false
		}
		start = parent
	}
}

func pathInsideDir(path, dir string) bool {
	path = filepath.Clean(path)
	dir = filepath.Clean(strings.TrimSpace(dir))
	if resolvedPath, err := filepath.EvalSymlinks(path); err == nil {
		path = filepath.Clean(resolvedPath)
	}
	if resolvedDir, err := filepath.EvalSymlinks(dir); err == nil {
		dir = filepath.Clean(resolvedDir)
	}
	if path == "" || dir == "" {
		return false
	}
	if path == dir {
		return true
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (s *AppContext) ReleaseFileWatcher(rootID, sessionKey string) {
	rootCtx, err := s.GetRootContext(rootID)
	if err != nil {
		return
	}

	s.mu.Lock()
	watcher := rootCtx.Watcher
	s.mu.Unlock()
	if watcher == nil {
		return
	}

	watcher.UnregisterSession(sessionKey)
	if watcher.SessionCount() > 0 {
		return
	}

	s.mu.Lock()
	if rootCtx.Watcher == watcher {
		rootCtx.Watcher = nil
	}
	s.mu.Unlock()
	watcher.Close()
}

func (s *AppContext) GetAgentPool() *agent.Pool {
	return s.Agents
}

func (s *AppContext) GetPreferences() *preferences.Store {
	return s.Prefs
}

func (s *AppContext) GetExternalSessionImporter(agentName string) (agenttypes.ExternalSessionImporter, error) {
	if s.Agents == nil {
		return nil, errors.New("agent pool not configured")
	}
	trimmed := strings.TrimSpace(agentName)
	if trimmed == "" {
		return nil, errors.New("agent required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.externalImporters == nil {
		s.externalImporters = make(map[string]agenttypes.ExternalSessionImporter)
	}
	if importer, ok := s.externalImporters[trimmed]; ok && importer != nil {
		return importer, nil
	}
	def, ok := s.Agents.Config().GetAgent(trimmed)
	if !ok {
		return nil, errors.New("agent not configured: " + trimmed)
	}
	importer, err := s.Agents.NewExternalSessionImporter(def)
	if err != nil {
		return nil, err
	}
	s.externalImporters[trimmed] = importer
	return importer, nil
}

func (s *AppContext) GetProber() *agent.Prober {
	return s.Prober
}

func (s *AppContext) GetDirRegistry() *fs.Registry {
	return s.Dirs
}

func (s *AppContext) GetRelayManager() *relay.Manager {
	return s.Relay
}

func (s *AppContext) GetRelayTipsService() *relay.TipsService {
	return s.RelayTips
}

func (s *AppContext) GetUpdateService() *update.Service {
	return s.Update
}

func (s *AppContext) GetWebPushService() *webpush.Service {
	return s.WebPush
}

func (s *AppContext) GetGitHubImportService() *githubimport.Service {
	return s.GitHub
}

func (s *AppContext) GetE2EEManager() *e2ee.Manager {
	return s.E2EE
}

func (s *AppContext) UpsertRoot(path string) (fs.RootInfo, error) {
	return s.UpsertRootWithMetaLocation(path, fs.MetaLocationProject)
}

func (s *AppContext) UpsertRootWithMetaLocation(path, metaLocation string) (fs.RootInfo, error) {
	if s.Dirs == nil {
		return fs.RootInfo{}, errors.New("registry not configured")
	}
	dir, err := s.Dirs.UpsertWithMetaLocation(path, metaLocation)
	if err == nil && s.Scheduled != nil {
		if reloadErr := s.Scheduled.ReloadRoot(dir.ID); reloadErr != nil {
			log.Printf("[scheduled-agent] reload.error root=%s err=%v", dir.ID, reloadErr)
		}
	}
	return dir, err
}

func (s *AppContext) RemoveRoot(path string) (fs.RootInfo, error) {
	if s.Dirs == nil {
		return fs.RootInfo{}, errors.New("registry not configured")
	}
	dir, err := s.Dirs.Remove(path)
	if err != nil {
		return fs.RootInfo{}, err
	}
	s.mu.Lock()
	rootCtx := s.roots[dir.ID]
	if rootCtx != nil {
		rootCtx.closed = true
	}
	delete(s.roots, dir.ID)
	s.mu.Unlock()
	if s.Kanban != nil {
		s.Kanban.CloseRoot(dir.ID)
	}
	if rootCtx != nil && rootCtx.Watcher != nil {
		rootCtx.Watcher.Close()
	}
	if rootCtx != nil && rootCtx.Session != nil {
		_ = rootCtx.Session.Shutdown()
	}
	if s.Scheduled != nil {
		s.Scheduled.RemoveRoot(dir.ID)
	}
	return dir, nil
}

func (s *AppContext) ReleaseRootResources(rootID string) {
	rootID = strings.TrimSpace(rootID)
	if rootID == "" {
		return
	}
	s.mu.Lock()
	rootCtx := s.roots[rootID]
	if rootCtx != nil {
		rootCtx.closed = true
	}
	delete(s.roots, rootID)
	s.mu.Unlock()
	if s.Kanban != nil {
		s.Kanban.CloseRoot(rootID)
	}
	if rootCtx == nil {
		return
	}
	if rootCtx.Watcher != nil {
		rootCtx.Watcher.Close()
	}
	if rootCtx.Session != nil {
		_ = rootCtx.Session.Shutdown()
	}
}

func (s *AppContext) RenameRoot(rootID, name, rootPath string) (fs.RootInfo, error) {
	if s.Dirs == nil {
		return fs.RootInfo{}, errors.New("registry not configured")
	}
	dir, err := s.Dirs.Rename(rootID, name, rootPath)
	if err != nil {
		return fs.RootInfo{}, err
	}
	s.ReleaseRootResources(rootID)
	if s.Scheduled != nil {
		if reloadErr := s.Scheduled.ReloadRoot(dir.ID); reloadErr != nil {
			log.Printf("[scheduled-agent] reload.error root=%s err=%v", dir.ID, reloadErr)
		}
	}
	return dir, nil
}

func (s *AppContext) ListRoots() []fs.RootInfo {
	if s.Dirs == nil {
		return []fs.RootInfo{}
	}
	roots := s.Dirs.List()
	active := make([]fs.RootInfo, 0, len(roots))
	for _, root := range roots {
		exists, err := managedRootExists(root)
		if err != nil {
			log.Printf("[registry] stat.root.error root=%s path=%s err=%v", root.ID, root.RootPath, err)
			active = append(active, root)
			continue
		}
		if exists {
			active = append(active, root)
			continue
		}
		s.removeMissingRoot(root)
	}
	return active
}

func managedRootExists(root fs.RootInfo) (bool, error) {
	path := strings.TrimSpace(root.RootPath)
	if path == "" {
		return false, nil
	}
	info, err := os.Stat(filepath.Clean(path))
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return info.IsDir(), nil
}

func (s *AppContext) removeMissingRoot(root fs.RootInfo) {
	if s == nil || s.Dirs == nil {
		return
	}
	dir, err := s.RemoveRoot(root.RootPath)
	if err != nil {
		log.Printf("[registry] remove.missing_root.error root=%s path=%s err=%v", root.ID, root.RootPath, err)
		s.ReleaseRootResources(root.ID)
		return
	}
	log.Printf("[registry] remove.missing_root root=%s path=%s", dir.ID, dir.RootPath)
}

func (s *AppContext) AddFileChangeListener(listener func(fs.FileChangeEvent)) {
	if listener == nil {
		return
	}
	s.mu.Lock()
	s.fileChangeListeners = append(s.fileChangeListeners, listener)
	s.mu.Unlock()
}

func (s *AppContext) AddFileChangeBatchListener(listener func(fs.FileChangeBatchEvent)) {
	if listener == nil {
		return
	}
	s.mu.Lock()
	s.fileChangeBatchListeners = append(s.fileChangeBatchListeners, listener)
	s.mu.Unlock()
}

func (s *AppContext) AddRelatedFileListener(listener func(fs.RelatedFileEvent)) {
	if listener == nil {
		return
	}
	s.mu.Lock()
	s.relatedFileListeners = append(s.relatedFileListeners, listener)
	s.mu.Unlock()
}

func (s *AppContext) emitFileChange(change fs.FileChangeEvent) {
	s.mu.RLock()
	listeners := append([]func(fs.FileChangeEvent){}, s.fileChangeListeners...)
	s.mu.RUnlock()
	for _, listener := range listeners {
		listener(change)
	}
}

func (s *AppContext) emitFileChangeBatch(change fs.FileChangeBatchEvent) {
	s.mu.RLock()
	listeners := append([]func(fs.FileChangeBatchEvent){}, s.fileChangeBatchListeners...)
	s.mu.RUnlock()
	for _, listener := range listeners {
		listener(change)
	}
}

func (s *AppContext) emitRelatedFile(change fs.RelatedFileEvent) {
	s.mu.RLock()
	listeners := append([]func(fs.RelatedFileEvent){}, s.relatedFileListeners...)
	s.mu.RUnlock()
	for _, listener := range listeners {
		listener(change)
	}
}

func (s *AppContext) GetSessionStreamHub() *StreamHub {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.streamHub == nil {
		s.streamHub = NewStreamHub(s.E2EE)
	}
	return s.streamHub
}

func (s *AppContext) SessionSupportsSteer(rootID string, sess *session.Session) bool {
	if s == nil || sess == nil || sess.Type == session.TypeCommand {
		return false
	}
	uc := &usecase.Service{Registry: s}
	return uc.SupportsSteer(rootID, sess.Key, session.InferAgentFromSession(sess))
}

func (s *AppContext) BroadcastSessionMetaUpdated(rootID string, sess *session.Session) {
	if sess == nil {
		s.GetSessionStreamHub().BroadcastAll(WSResponse{Type: "session.meta.updated"})
		return
	}
	agentName := strings.TrimSpace(session.InferAgentFromSession(sess))
	if agentName == "" {
		agentName = strings.TrimSpace(usecase.ActiveTurnAgent(rootID, sess.Key))
	}
	mode, effort, fastService := sessionDisplaySettings(sess)
	s.GetSessionStreamHub().BroadcastAll(WSResponse{
		Type: "session.meta.updated",
		Payload: map[string]any{
			"root_id": rootID,
			"session": map[string]any{
				"key":                 sess.Key,
				"type":                sess.Type,
				"parent_session_key":  sess.ParentSessionKey,
				"parent_tool_call_id": sess.ParentToolCallID,
				"source":              sess.Source,
				"source_type":         usecase.ParseSessionSourceType(sess.Source),
				"task_id":             sess.TaskID,
				"name":                sess.Name,
				"agent":               agentName,
				"model":               sess.Model,
				"mode":                mode,
				"effort":              effort,
				"fast_service":        fastService,
				"plan_mode":           sess.PlanMode,
				"supports_steer":      s.SessionSupportsSteer(rootID, sess),
				"related_worktree":    sess.RelatedWorktree,
				"pending":             s.GetSessionStreamHub().SessionPending(sess.Key),
				"background_tasks":    backgroundTasksOrEmpty(s.GetSessionStreamHub().SessionBackgroundTasks(sess.Key)),
				"updated_at":          sess.UpdatedAt,
			},
		},
	})
}

func (s *AppContext) BroadcastAgentStatusChanged(agentName string) {
	agentName = strings.TrimSpace(agentName)
	if s == nil || agentName == "" || s.GetProber() == nil {
		return
	}
	status, ok := s.GetProber().GetStatus(agentName)
	if !ok {
		return
	}
	statuses := []agent.Status{status}
	if prefs := s.GetPreferences(); prefs != nil {
		statuses = prefs.ApplyAgentDefaults(statuses)
	}
	status = applyAgentAPIProviderCapabilities(statuses)[0]
	s.GetSessionStreamHub().BroadcastAll(WSResponse{
		Type: "agent.status.changed",
		Payload: map[string]any{
			"name":                             status.Name,
			"protocol":                         status.Protocol,
			"installed":                        status.Installed,
			"available":                        status.Available,
			"version":                          status.Version,
			"error":                            status.Error,
			"last_probe":                       status.LastProbe,
			"current_model_id":                 status.CurrentModelID,
			"current_mode_id":                  status.CurrentModeID,
			"default_model_id":                 status.DefaultModelID,
			"default_effort":                   status.DefaultEffort,
			"default_fast_service":             status.DefaultFastService,
			"last_used":                        status.LastUsed,
			"supports_api_provider_switch":     status.SupportsAPIProviderSwitch,
			"supported_api_provider_protocols": status.SupportedAPIProviderProtocols,
			"supports_fast_service":            status.SupportsFastService,
			"supports_steer":                   status.SupportsSteer,
			"efforts":                          status.Efforts,
			"models":                           status.Models,
			"modes":                            status.Modes,
			"models_error":                     status.ModelsError,
			"modes_error":                      status.ModesError,
			"commands":                         status.Commands,
			"commands_error":                   status.CommandsError,
		},
	})
}

func (s *AppContext) BroadcastSessionBackgroundTasks(rootID, sessionKey string, tasks []agenttypes.BackgroundTask) {
	if s == nil || s.GetSessionStreamHub() == nil {
		return
	}
	s.GetSessionStreamHub().BroadcastSessionBackgroundTasks(rootID, sessionKey, tasks)
}

func backgroundTasksOrEmpty(tasks []agenttypes.BackgroundTask) []agenttypes.BackgroundTask {
	if len(tasks) == 0 {
		return []agenttypes.BackgroundTask{}
	}
	return tasks
}

func (s *AppContext) SetSessionPendingReply(rootID, sessionKey, sessionTitle string) {
	s.GetSessionStreamHub().SetPendingReply(rootID, sessionKey, sessionTitle)
}

func (s *AppContext) BroadcastSessionUserMessage(rootID, sessionKey, sessionType, sessionName, agentName, model, mode, effort, fastService string, planMode bool, content string) {
	s.BroadcastSessionUserMessageAt(rootID, sessionKey, sessionType, sessionName, agentName, model, mode, effort, fastService, planMode, content, time.Now().UTC(), nil)
}

func (s *AppContext) BroadcastSessionUserMessageAt(rootID, sessionKey, sessionType, sessionName, agentName, model, mode, effort, fastService string, planMode bool, content string, timestamp time.Time, selection *session.ExchangeSelection, baseExchangeSeq ...int) {
	s.ClearTaskAuxFlagsForSession(rootID, sessionKey)
	s.GetSessionStreamHub().BroadcastSessionUserMessageAt(rootID, sessionKey, sessionType, sessionName, agentName, model, mode, effort, fastService, planMode, content, timestamp, "", false, selection, baseExchangeSeq...)
}

func (s *AppContext) BroadcastSessionUpdate(rootID, sessionKey string, update agenttypes.Event) {
	if update.Silent && update.Type == agenttypes.EventTypeToolUpdate {
		if toolCall, ok := update.Data.(agenttypes.ToolCall); ok {
			s.BroadcastSessionToolCallUpdated(rootID, sessionKey, toolCall)
			return
		}
	}
	event := updateToEvent(update)
	if event == nil {
		return
	}
	s.updateTaskAuxFlagsFromEvent(rootID, sessionKey, event)
	s.notifyAskUserIfNeeded(rootID, sessionKey, event)
	s.GetSessionStreamHub().BroadcastSessionStream(rootID, sessionKey, event)
}

// BroadcastSessionToolCallUpdated pushes an out-of-band tool-call state change
// (e.g. a background command that settled while its session was idle) to all
// connected clients without opening a stream turn.
func (s *AppContext) BroadcastSessionToolCallUpdated(rootID, sessionKey string, toolCall agenttypes.ToolCall) {
	s.GetSessionStreamHub().BroadcastSessionToolCallUpdated(rootID, sessionKey, toolCall)
}

// BroadcastOutOfTurnUpdate forwards an observer update that arrives outside a
// user turn. Silent tool-call updates (a card from an earlier turn settling
// while the session is idle) go out as session.tool_call.updated so clients
// patch the existing card instead of appending a turn-less stream event.
func (s *AppContext) BroadcastOutOfTurnUpdate(rootID, sessionKey string, update agenttypes.Event) {
	if update.Silent && update.Type == agenttypes.EventTypeToolUpdate {
		if toolCall, ok := update.Data.(agenttypes.ToolCall); ok {
			s.BroadcastSessionToolCallUpdated(rootID, sessionKey, toolCall)
			return
		}
	}
	s.BroadcastSessionUpdate(rootID, sessionKey, update)
}

func (s *AppContext) BroadcastSessionError(rootID, sessionKey, message string) {
	s.UpdateTaskSessionErrorForSession(rootID, sessionKey, message)
	s.GetSessionStreamHub().BroadcastSessionStream(rootID, sessionKey, &StreamEvent{
		Type: "error",
		Data: map[string]string{"message": normalizeAgentErrorMessage(errors.New(message))},
	})
}

func (s *AppContext) ClearTaskAuxFlagsForSession(rootID, sessionKey string) {
	empty := ""
	no := false
	s.updateTaskAuxFlagsForSession(rootID, sessionKey, kanban.TaskAuxFlagsPatch{
		AskUserWaiting: &no,
		HasPlan:        &no,
		HasTodos:       &no,
		HasTask:        &no,
		SessionError:   &empty,
	}, "aux_flags_cleared")
}

func (s *AppContext) UpdateTaskSessionErrorForSession(rootID, sessionKey, message string) {
	trimmed := strings.TrimSpace(message)
	if trimmed == "" {
		return
	}
	s.updateTaskAuxFlagsForSession(rootID, sessionKey, kanban.TaskAuxFlagsPatch{
		SessionError: &trimmed,
	}, "agent_session_error")
}

func (s *AppContext) BroadcastSessionDone(rootID, sessionKey, requestID string) {
	notifyDone := true
	if hub := s.GetSessionStreamHub(); hub != nil && len(hub.SessionBackgroundTasks(sessionKey)) > 0 {
		notifyDone = false
	}
	s.completeSession(rootID, sessionKey, requestID, notifyDone)
}

// BroadcastSessionDoneSilent clears pending state without firing completion
// notifications or client sound chimes (used for empty/aborted out-of-turn runs).
func (s *AppContext) BroadcastSessionDoneSilent(rootID, sessionKey, requestID string) {
	s.completeSession(rootID, sessionKey, requestID, false)
}

// BroadcastSubSessionDone finishes a child (subagent) session. The done event
// still reaches open clients, but it does not raise a standalone notification:
// subagent completions would otherwise push once per child on top of the
// parent's own done notification. Subagent AskUserQuestion notifications keep
// flowing through BroadcastSessionUpdate.
func (s *AppContext) BroadcastSubSessionDone(rootID, sessionKey string) {
	s.completeSession(rootID, sessionKey, "", false)
	// The child's own stream/done events only reach clients viewing that child.
	// Broadcast the metadata so every open session list sees the reply
	// indicator clear without having to open the child first.
	manager, err := s.GetSessionManager(rootID)
	if err != nil {
		return
	}
	child, err := manager.Get(context.Background(), sessionKey, 0)
	if err != nil || child == nil {
		return
	}
	s.BroadcastSessionMetaUpdated(rootID, child)
}

func (s *AppContext) completeSession(rootID, sessionKey, requestID string, notifyDone bool) {
	hub := s.GetSessionStreamHub()
	pending := hub.PendingSessionSnapshot(sessionKey)
	activityAt := hub.PendingActivityAt(sessionKey)
	var sessAgent string
	if manager, err := s.GetSessionManager(rootID); err == nil {
		if sess, getErr := manager.Get(context.Background(), sessionKey, 0); getErr == nil && sess != nil {
			sessAgent = strings.TrimSpace(session.InferAgentFromSession(sess))
			if sess.UpdatedAt.After(activityAt) {
				activityAt = sess.UpdatedAt
			}
		}
	}
	if sessAgent == "" {
		sessAgent = strings.TrimSpace(usecase.ActiveTurnAgent(rootID, sessionKey))
	}
	if notifyDone {
		sendSessionDoneNotification(s, rootID, sessionKey, requestID, pending)
	}
	hub.ClearSessionPending(sessionKey)
	if notifyDone {
		hub.BroadcastSessionDone(rootID, sessionKey, requestID)
	} else {
		hub.BroadcastSessionDoneSilent(rootID, sessionKey, requestID)
	}
	// Bound clients learn the reply ended from session.done. Everyone else only
	// holds a session list, so the pending flag has to be broadcast globally.
	hub.BroadcastSessionPending(rootID, sessionKey, false, activityAt)
	if sessAgent != "" {
		if pool := s.GetAgentPool(); pool != nil {
			pool.RefreshAntigravityQuotaAsync(sessAgent, true)
			pool.RefreshCodexRateLimitsAsync(sessAgent, true)
		}
	}
	if service, err := s.GetKanbanService(); err == nil {
		service.Schedule(rootID)
	}
}

// Package-level seam so tests can observe done notifications without wiring up
// web push or a notification script.
var sendSessionDoneNotification = func(s *AppContext, rootID, sessionKey, requestID string, pending PendingSessionSnapshot) {
	s.notifySessionDone(rootID, sessionKey, requestID, pending)
}

func (s *AppContext) BroadcastScheduledTaskDone(rootID, taskID, taskName, sessionKey, summary string) {
	s.notifyScheduled(rootID, taskID, taskName, sessionKey, summary, "", true)
}

func (s *AppContext) BroadcastScheduledTaskFailed(rootID, taskID, taskName, sessionKey, message string) {
	s.notifyScheduled(rootID, taskID, taskName, sessionKey, "", message, false)
}

func (s *AppContext) notifySessionDone(rootID, sessionKey, requestID string, pending PendingSessionSnapshot) {
	if s == nil {
		return
	}
	if strings.HasPrefix(strings.TrimSpace(requestID), "scheduled:") {
		return
	}
	if manager, err := s.GetSessionManager(rootID); err == nil && manager != nil {
		if sess, err := manager.Get(context.Background(), sessionKey, 0); err == nil && sess != nil && strings.TrimSpace(sess.ParentSessionKey) != "" {
			return
		}
	}
	rootTitle := s.rootTitle(rootID)
	sessionTitle := strings.TrimSpace(pending.SessionTitle)
	if sessionTitle == "" {
		sessionTitle = s.sessionTitle(rootID, sessionKey)
	}
	summary := strings.TrimSpace(pending.Summary)
	eventID := strings.TrimSpace(requestID)
	if eventID == "" {
		eventID = "session.done:" + rootID + ":" + sessionKey + ":" + pending.UpdatedAt.Format(time.RFC3339Nano)
	}
	payload := notify.BuildSessionPayload(notify.SessionNotification{
		Type:         "session.done",
		RootID:       rootID,
		RootTitle:    rootTitle,
		SessionKey:   sessionKey,
		SessionTitle: sessionTitle,
		Summary:      summary,
		EventID:      eventID,
	})
	s.notifyPayload(context.Background(), eventID, payload)
}

func (s *AppContext) notifyAskUserIfNeeded(rootID, sessionKey string, event *StreamEvent) {
	if s == nil || event == nil || event.Type != string(agenttypes.EventTypeToolCall) {
		return
	}
	toolCall, ok := event.Data.(agenttypes.ToolCall)
	if !ok || toolCall.Kind != agenttypes.ToolKindAskUser {
		return
	}
	payload := notify.BuildSessionPayload(notify.SessionNotification{
		Type:         "session.ask_user",
		RootID:       rootID,
		RootTitle:    s.rootTitle(rootID),
		SessionKey:   sessionKey,
		SessionTitle: s.sessionTitle(rootID, sessionKey),
		Summary:      askUserSummary(toolCall),
		EventID:      "session.ask_user:" + rootID + ":" + sessionKey + ":" + toolCall.CallID,
	})
	s.notifyPayload(context.Background(), notify.EventID(payload), payload)
}

func (s *AppContext) updateTaskAuxFlagsFromEvent(rootID, sessionKey string, event *StreamEvent) {
	if s == nil || event == nil {
		return
	}
	patch := kanban.TaskAuxFlagsPatch{}
	eventType := ""
	switch event.Type {
	case string(agenttypes.EventTypeToolCall):
		toolCall, ok := event.Data.(agenttypes.ToolCall)
		if !ok {
			return
		}
		switch toolCall.Kind {
		case agenttypes.ToolKindAskUser:
			value := true
			patch.AskUserWaiting = &value
			eventType = "aux_ask_user_waiting"
		case agenttypes.ToolKindTask:
			value := true
			patch.HasTask = &value
			eventType = "aux_task_seen"
		default:
			return
		}
	case string(agenttypes.EventTypeToolUpdate):
		toolCall, ok := event.Data.(agenttypes.ToolCall)
		if !ok || toolCall.Kind != agenttypes.ToolKindAskUser || strings.TrimSpace(toolCall.Status) != "complete" {
			return
		}
		value := false
		patch.AskUserWaiting = &value
		eventType = "aux_ask_user_answered"
	case string(agenttypes.EventTypePlanUpdate):
		value := true
		patch.HasPlan = &value
		eventType = "aux_plan_seen"
	case string(agenttypes.EventTypeTodoUpdate):
		value := true
		patch.HasTodos = &value
		eventType = "aux_todos_seen"
	default:
		return
	}
	s.updateTaskAuxFlagsForSession(rootID, sessionKey, patch, eventType)
}

func (s *AppContext) updateTaskAuxFlagsForSession(rootID, sessionKey string, patch kanban.TaskAuxFlagsPatch, eventType string) {
	if s == nil {
		return
	}
	manager, err := s.GetSessionManager(rootID)
	if err != nil {
		return
	}
	sess, err := manager.Get(context.Background(), sessionKey, 0)
	if err != nil || sess == nil || strings.TrimSpace(sess.TaskID) == "" {
		return
	}
	svc, err := s.GetKanbanService()
	if err != nil {
		return
	}
	if _, err := svc.UpdateTaskAuxFlags(context.Background(), rootID, sess.TaskID, patch, eventType); err != nil {
		log.Printf("[kanban] task.aux_flags.update.error root=%s task=%s session=%s err=%v", rootID, sess.TaskID, sessionKey, err)
	}
}

func (s *AppContext) notifyScheduled(rootID, taskID, taskName, sessionKey, summary, message string, success bool) {
	if s == nil {
		return
	}
	if strings.TrimSpace(summary) == "" && success {
		summary = s.sessionSummary(rootID, sessionKey)
	}
	eventID := "scheduled:" + rootID + ":" + taskID + ":" + time.Now().UTC().Format(time.RFC3339Nano)
	payload := notify.BuildScheduledPayload(notify.ScheduledNotification{
		RootID:     rootID,
		RootTitle:  s.rootTitle(rootID),
		TaskID:     taskID,
		TaskName:   taskName,
		SessionKey: sessionKey,
		Summary:    summary,
		Error:      message,
		Success:    success,
		EventID:    eventID,
	})
	s.notifyPayload(context.Background(), eventID, payload)
}

func (s *AppContext) notifyPayload(ctx context.Context, eventID string, payload notify.Payload) {
	if s == nil {
		return
	}
	if s.WebPush != nil && s.WebPush.Enabled() {
		if s.hasFocusedClient() {
			log.Printf("[webpush] suppress.focused event=%s type=%s", eventID, payload.Type)
		} else {
			s.WebPush.NotifyPayload(ctx, eventID, payload)
		}
	}
	if s.Notify != nil && s.Notify.Enabled() {
		s.Notify.NotifyPayload(ctx, payload)
	}
}

func (s *AppContext) hasFocusedClient() bool {
	if s == nil {
		return false
	}
	return s.GetSessionStreamHub().HasFocusedClient()
}

func (s *AppContext) rootTitle(rootID string) string {
	if s == nil || s.Dirs == nil {
		return strings.TrimSpace(rootID)
	}
	root, ok := s.Dirs.Get(rootID)
	if !ok {
		return strings.TrimSpace(rootID)
	}
	return firstNonBlank(root.Name, root.ID)
}

func (s *AppContext) sessionTitle(rootID, sessionKey string) string {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" {
		return ""
	}
	manager, err := s.GetSessionManager(rootID)
	if err != nil {
		return ""
	}
	sess, err := manager.Get(context.Background(), sessionKey, 0)
	if err != nil || sess == nil {
		return ""
	}
	return strings.TrimSpace(sess.Name)
}

func (s *AppContext) sessionSummary(rootID, sessionKey string) string {
	if strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" {
		return ""
	}
	manager, err := s.GetSessionManager(rootID)
	if err != nil {
		return ""
	}
	sess, err := manager.Get(context.Background(), sessionKey, 0)
	if err != nil || sess == nil || len(sess.Exchanges) == 0 {
		return ""
	}
	for i := len(sess.Exchanges) - 1; i >= 0; i-- {
		if strings.TrimSpace(sess.Exchanges[i].Role) == "assistant" {
			return lastRunes(strings.TrimSpace(sess.Exchanges[i].Content), notify.BodyMaxRunes)
		}
	}
	return ""
}

func askUserSummary(toolCall agenttypes.ToolCall) string {
	if len(toolCall.Content) > 0 {
		for _, item := range toolCall.Content {
			if strings.TrimSpace(item.Text) != "" {
				return strings.TrimSpace(item.Text)
			}
		}
	}
	if toolCall.Meta != nil {
		if questions, ok := toolCall.Meta["questions"].([]agenttypes.AskUserQuestionItem); ok && len(questions) > 0 {
			return strings.TrimSpace(questions[0].Question)
		}
		if input := strings.TrimSpace(stringMetaValue(toolCall.Meta, "input")); input != "" {
			return "需要确认：" + lastRunes(input, notify.BodyMaxRunes)
		}
	}
	return "需要你继续输入"
}

func stringMetaValue(meta map[string]any, key string) string {
	if meta == nil {
		return ""
	}
	value, _ := meta[key].(string)
	return strings.TrimSpace(value)
}

func firstNonBlank(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func (s *AppContext) GetCandidateRegistry() *usecase.CandidateRegistry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.candidateRegistry == nil {
		registry := usecase.NewCandidateRegistry()
		registry.Register(usecase.NewFileCandidateProvider())
		if store, err := usecase.NewPromptStore(); err == nil {
			registry.Register(usecase.NewPromptCandidateProvider(store))
		}
		registry.Register(usecase.NewSkillCandidateProvider())
		registry.Register(usecase.NewCommandCandidateProvider(func() usecase.ShellHistorySpec {
			if s.Agents == nil {
				return usecase.ShellHistorySpec{}
			}
			cfg := s.Agents.Config()
			shells := make([]commandexec.ShellSpec, 0, len(cfg.Shells))
			for _, shell := range cfg.Shells {
				shells = append(shells, commandexec.ShellSpec{
					Command:       shell.Command,
					Args:          append([]string(nil), shell.Args...),
					LongShellArgs: append([]string(nil), shell.LongShellArgs...),
					CommandPrefix: shell.CommandPrefix,
				})
			}
			if shell, ok := commandexec.ResolveConfiguredShell(shells); ok {
				return usecase.ShellHistorySpec{Command: shell.Command}
			}
			return usecase.ShellHistorySpec{}
		}))
		registry.Register(usecase.NewSlashCommandCandidateProvider(
			func(agentName string) (agent.Status, bool) {
				if s.Prober == nil {
					return agent.Status{}, false
				}
				return s.Prober.GetStatus(agentName)
			},
			func(ctx context.Context, _ string, sessionKey, agentName string) ([]agenttypes.CommandInfo, bool) {
				pool := s.GetAgentPool()
				if pool == nil {
					return nil, false
				}
				sess, ok := pool.Get(usecase.AgentPoolSessionKey(sessionKey, agentName))
				if !ok || sess == nil {
					return nil, false
				}
				commands, err := sess.ListCommands(ctx)
				if err != nil || len(commands.Commands) == 0 {
					return nil, false
				}
				return commands.Commands, true
			},
		))
		s.candidateRegistry = registry
	}
	return s.candidateRegistry
}

// StopTaskExecution requests cancellation without releasing the scheduler slot.
// The kanban runner releases it only after SendMessage returns.
func (s *AppContext) StopTaskExecution(ctx context.Context, task kanban.Task) error {
	if task.MainSessionKey == "" {
		return nil
	}
	uc := &usecase.Service{Registry: s}
	return uc.CancelSessionTurn(ctx, usecase.CancelSessionTurnInput{RootID: task.RootID, Key: task.MainSessionKey})
}

func (s *AppContext) ValidateTaskAgent(stage kanban.StageTemplate) error {
	if s.GetProber() == nil {
		return nil
	}
	return validateTaskAgentStage(stage, s.GetProber().GetConfiguredStatuses())
}

func validateTaskAgentStage(stage kanban.StageTemplate, statuses []agent.Status) error {
	agentName := strings.TrimSpace(stage.Agent)
	var status agent.Status
	found := false
	for _, candidate := range statuses {
		if candidate.Name == agentName {
			status = candidate
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("unknown agent %q; query available agents first", stage.Agent)
	}

	model := strings.TrimSpace(stage.Model)
	var selectedModel *agenttypes.ModelInfo
	if model != "" && len(status.Models) > 0 {
		for i := range status.Models {
			if strings.TrimSpace(status.Models[i].ID) == model {
				selectedModel = &status.Models[i]
				break
			}
		}
		if selectedModel == nil {
			return fmt.Errorf("model %q is not supported by agent %q", model, status.Name)
		}
	}

	mode := strings.TrimSpace(stage.Mode)
	if mode != "" {
		if len(status.Modes) > 0 {
			modeSupported := false
			for _, item := range status.Modes {
				if strings.TrimSpace(item.ID) == mode {
					modeSupported = true
					break
				}
			}
			if !modeSupported {
				return fmt.Errorf("mode %q is not supported by agent %q", mode, status.Name)
			}
		} else if status.Available {
			return fmt.Errorf("mode %q is not supported by agent %q", mode, status.Name)
		}
	}

	effort := strings.TrimSpace(stage.Effort)
	if effort != "" {
		var allowedEfforts []string
		if selectedModel != nil {
			if !selectedModel.SupportEffort {
				return fmt.Errorf("effort %q is not supported by model %q on agent %q", effort, selectedModel.ID, status.Name)
			}
			if len(selectedModel.Efforts) > 0 {
				allowedEfforts = selectedModel.Efforts
			} else {
				allowedEfforts = status.Efforts
			}
		} else {
			allowedEfforts = status.Efforts
		}
		if len(allowedEfforts) > 0 {
			effortSupported := false
			for _, item := range allowedEfforts {
				if strings.TrimSpace(item) == effort {
					effortSupported = true
					break
				}
			}
			if !effortSupported {
				return fmt.Errorf("effort %q is not supported by agent %q (supported: %s)", effort, status.Name, strings.Join(allowedEfforts, ", "))
			}
		} else if status.Available || len(status.Models) > 0 {
			return fmt.Errorf("effort %q is not supported by agent %q", effort, status.Name)
		}
	}

	return nil
}

func (s *AppContext) TaskDeleted(root, id string) {
	s.GetSessionStreamHub().BroadcastAll(WSResponse{Type: "task.deleted", Payload: map[string]any{"root_id": root, "task_id": id}})
}
