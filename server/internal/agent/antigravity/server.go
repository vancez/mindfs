package antigravity

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	cliServerDiscoveryFilename  = "cli-server.json"
	maxDaemonDiscoveryFileBytes = 64 * 1024
	serverHealthCheckInterval   = 5 * time.Second
	managedServerStartTimeout   = 25 * time.Second
)

type managedProcessTree interface {
	Close() error
}

// OpenOptions describes how to connect to or spawn an Antigravity ConnectRPC session.
type OpenOptions struct {
	AgentName       string
	SessionKey      string
	Model           string
	Mode            string
	Effort          string
	PlanMode        bool
	Probe           bool
	RootPath        string
	Command         string
	Args            []string
	Env             map[string]string
	ResumeSessionID string
	ForkSessionID   string
	ForkAtStepIndex *int
	SideQuestion    bool
}

type daemonDiscoveryInfo struct {
	PID           int    `json:"pid"`
	HTTPSPort     int    `json:"httpsPort"`
	HTTPPort      int    `json:"httpPort"`
	Port          int    `json:"port"`
	LSVersion     string `json:"lsVersion"`
	Version       string `json:"version"`
	CSRFToken     string `json:"csrfToken"`
	SubclientType string `json:"subclientType,omitempty"`
	Mode          string `json:"mode,omitempty"`
}

func (d *daemonDiscoveryInfo) normalize(isCLIServer bool) bool {
	if d == nil {
		return false
	}
	if isCLIServer && d.PID <= 0 {
		return false
	}
	if d.HTTPSPort < 0 || d.HTTPSPort > 65535 ||
		d.HTTPPort < 0 || d.HTTPPort > 65535 ||
		d.Port < 0 || d.Port > 65535 {
		return false
	}
	if d.HTTPSPort == 0 && d.HTTPPort == 0 && d.Port > 0 {
		d.HTTPPort = d.Port
	}
	if d.HTTPSPort == 0 && d.HTTPPort == 0 {
		return false
	}
	d.CSRFToken = strings.TrimSpace(d.CSRFToken)
	d.LSVersion = strings.TrimSpace(firstNonEmpty(d.LSVersion, d.Version))
	d.Mode = strings.TrimSpace(d.Mode)
	return true
}

func (d daemonDiscoveryInfo) candidateURLs() []string {
	var urls []string
	if d.HTTPPort > 0 {
		urls = append(urls, fmt.Sprintf("http://127.0.0.1:%d", d.HTTPPort))
	}
	if d.HTTPSPort > 0 {
		urls = append(urls, fmt.Sprintf("https://127.0.0.1:%d", d.HTTPSPort))
	}
	return urls
}

type managedServerProcess struct {
	cmd       *exec.Cmd
	tree      managedProcessTree
	stdin     io.WriteCloser
	pid       int
	token     string
	waitDone  chan struct{}
	waitErr   error
	output    *tailBuffer
	closeOnce sync.Once
}

func (p *managedServerProcess) exited() bool {
	if p == nil || p.waitDone == nil {
		return true
	}
	select {
	case <-p.waitDone:
		return true
	default:
		return false
	}
}

func (p *managedServerProcess) close() {
	if p == nil {
		return
	}
	p.closeOnce.Do(p.closeOnceDo)
}

func (p *managedServerProcess) closeOnceDo() {
	// If this process uses an ACP stdio host, close stdin first so agy shuts
	// down cleanly and removes its cli_<port>.json discovery file.
	if p.stdin != nil {
		_ = p.stdin.Close()
		if p.waitDone != nil {
			select {
			case <-p.waitDone:
				if p.tree != nil {
					_ = p.tree.Close()
				}
				return
			case <-time.After(1500 * time.Millisecond):
			}
		}
	}
	if p.tree != nil {
		_ = p.tree.Close()
	}
	if p.waitDone != nil {
		select {
		case <-p.waitDone:
		case <-time.After(3 * time.Second):
		}
	}
}

type tailBuffer struct {
	mu       sync.Mutex
	maxBytes int
	buf      []byte
}

func newTailBuffer(maxBytes int) *tailBuffer {
	if maxBytes <= 0 {
		maxBytes = 4096
	}
	return &tailBuffer{maxBytes: maxBytes}
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(p) >= b.maxBytes {
		b.buf = append(b.buf[:0], p[len(p)-b.maxBytes:]...)
		return len(p), nil
	}
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.maxBytes {
		drop := len(b.buf) - b.maxBytes
		copy(b.buf, b.buf[drop:])
		b.buf = b.buf[:b.maxBytes]
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.buf))
}

type serverInstance struct {
	client        *Client
	pid           int
	version       string
	managed       *managedServerProcess
	lastHealthyAt time.Time
	models        *modelCatalog
	commands      *slashCommandCatalog
}

// Runtime manages shared Antigravity ConnectRPC server connections per agent name.
type Runtime struct {
	processCtx      context.Context
	mu              sync.Mutex
	instances       map[string]*serverInstance
	startLocks      map[string]*sync.Mutex
	serverRunFailed bool
	closed          bool

	// Test seams (nil in production).
	overrideClientFn func(agentName string) (*Client, bool)
	daemonDirsFn     func(env map[string]string) []string
	startManagedFn   func(ctx context.Context, opts OpenOptions, dirs []string) (*serverInstance, error)
	startProcessFn   func(cmd *exec.Cmd) (managedProcessTree, error)
}

func (r *Runtime) startProcess(cmd *exec.Cmd) (managedProcessTree, error) {
	if r != nil && r.startProcessFn != nil {
		return r.startProcessFn(cmd)
	}
	return startManagedProcess(cmd)
}

// NewRuntime creates a new Antigravity ConnectRPC runtime.
func NewRuntime(processCtx context.Context) *Runtime {
	if processCtx == nil {
		processCtx = context.Background()
	}
	return &Runtime{
		processCtx: processCtx,
		instances:  make(map[string]*serverInstance),
		startLocks: make(map[string]*sync.Mutex),
	}
}

func (r *Runtime) startLock(key string) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.startLocks == nil {
		r.startLocks = make(map[string]*sync.Mutex)
	}
	lock := r.startLocks[key]
	if lock == nil {
		lock = &sync.Mutex{}
		r.startLocks[key] = lock
	}
	return lock
}

func (r *Runtime) isServerRunFailed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.serverRunFailed
}

func (r *Runtime) markServerRunFailed() {
	r.mu.Lock()
	r.serverRunFailed = true
	r.mu.Unlock()
}

// HasInstance reports whether agentName currently has a live connected server instance.
func (r *Runtime) HasInstance(agentName string) bool {
	if r == nil {
		return false
	}
	key := normalizeAgentKey(agentName)
	r.mu.Lock()
	inst := r.instances[key]
	r.mu.Unlock()
	return inst != nil && inst.client != nil && (inst.managed == nil || !inst.managed.exited())
}

// ProcessIDs returns the PIDs of active connected Antigravity servers keyed by agent name.
func (r *Runtime) ProcessIDs() map[string]int {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]int, len(r.instances))
	for name, inst := range r.instances {
		if inst != nil && inst.pid > 0 {
			out[name] = inst.pid
		}
	}
	return out
}

// Close terminates any MindFS-managed server for agentName and drops its cached client.
// Externally-started shared `agy server` instances are detached without being killed.
func (r *Runtime) Close(agentName string) error {
	if r == nil {
		return nil
	}
	key := normalizeAgentKey(agentName)
	r.mu.Lock()
	inst := r.instances[key]
	delete(r.instances, key)
	r.mu.Unlock()

	if inst != nil {
		if inst.client != nil {
			inst.client.CloseIdleConnections()
		}
		if inst.managed != nil {
			inst.managed.close()
		}
	}
	return nil
}

// CloseAll detaches all clients and terminates any MindFS-managed server subprocesses.
func (r *Runtime) CloseAll() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.closed = true
	instances := r.instances
	r.instances = make(map[string]*serverInstance)
	r.mu.Unlock()

	for _, inst := range instances {
		if inst == nil {
			continue
		}
		if inst.client != nil {
			inst.client.CloseIdleConnections()
		}
		if inst.managed != nil {
			inst.managed.close()
		}
	}
}

// EnsureInstance returns a live, verified serverInstance for the given agent options.
// It prefers attaching to an existing healthy shared Antigravity server so MCP servers are
// never duplicated, and automatically launches a single managed local server if none is active.
func (r *Runtime) EnsureInstance(ctx context.Context, opts OpenOptions) (*serverInstance, error) {
	if r == nil {
		return nil, errors.New("antigravity runtime not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	key := normalizeAgentKey(opts.AgentName)

	// Fast path: reuse healthy cached instance without taking the per-agent startup lock.
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, errors.New("antigravity runtime closed")
	}
	if r.overrideClientFn != nil {
		if client, ok := r.overrideClientFn(key); ok && client != nil {
			inst := r.instances[key]
			if inst == nil || inst.client != client {
				inst = &serverInstance{
					client:        client,
					lastHealthyAt: time.Now(),
					models:        newModelCatalog(),
					commands:      newSlashCommandCatalog(),
				}
				r.instances[key] = inst
			}
			r.mu.Unlock()
			return inst, nil
		}
	}
	existing := r.instances[key]
	r.mu.Unlock()

	if existing != nil && existing.client != nil &&
		(existing.managed == nil || !existing.managed.exited()) &&
		time.Since(existing.lastHealthyAt) < serverHealthCheckInterval {
		return existing, nil
	}

	// Serialize discovery and startup per agent so concurrent callers (probe,
	// session open, external delta sync, quota) never race to spawn duplicates.
	startMu := r.startLock(key)
	startMu.Lock()
	defer startMu.Unlock()

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, errors.New("antigravity runtime closed")
	}
	existing = r.instances[key]
	r.mu.Unlock()

	if existing != nil && existing.client != nil {
		if existing.managed != nil && existing.managed.exited() {
			_ = r.Close(key)
		} else if time.Since(existing.lastHealthyAt) < serverHealthCheckInterval {
			return existing, nil
		} else {
			probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			err := existing.client.GetStatus(probeCtx)
			cancel()
			if err == nil {
				r.mu.Lock()
				if r.instances[key] == existing {
					existing.lastHealthyAt = time.Now()
				}
				r.mu.Unlock()
				return existing, nil
			}
			_ = r.Close(key)
		}
	}

	// 1. Try discovering an already-running shared Antigravity server
	// (cli-server.json / hub_*.json / ls_*.json). Never hijack unrelated cli_*.json.
	dirs := r.resolveDaemonDirs(opts.Env)
	if inst, ok := discoverHealthyServer(ctx, dirs, 0, ""); ok {
		log.Printf("[antigravity/rpc] attached existing server agent=%s pid=%d url=%s version=%s", key, inst.pid, inst.client.BaseURL(), inst.version)
		return r.storeInstance(key, inst)
	}

	// 2. Start a single managed local server.
	inst, err := r.startManagedServer(ctx, opts, dirs)
	if err != nil {
		return nil, err
	}
	log.Printf("[antigravity/rpc] started managed server agent=%s pid=%d url=%s version=%s", key, inst.pid, inst.client.BaseURL(), inst.version)
	return r.storeInstance(key, inst)
}

func (r *Runtime) storeInstance(key string, inst *serverInstance) (*serverInstance, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		if inst.client != nil {
			inst.client.CloseIdleConnections()
		}
		if inst.managed != nil {
			inst.managed.close()
		}
		return nil, errors.New("antigravity runtime closed")
	}
	if prev := r.instances[key]; prev != nil && prev != inst {
		// Another goroutine won the race; keep prev and release ours.
		if inst.client != nil {
			inst.client.CloseIdleConnections()
		}
		if inst.managed != nil {
			inst.managed.close()
		}
		return prev, nil
	}
	r.instances[key] = inst
	return inst, nil
}

func (r *Runtime) resolveDaemonDirs(env map[string]string) []string {
	if r != nil && r.daemonDirsFn != nil {
		return r.daemonDirsFn(env)
	}
	return defaultDaemonDirs(env)
}

func defaultDaemonDirs(env map[string]string) []string {
	var candidates []string
	addDir := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		clean := filepath.Clean(dir)
		if filepath.Base(clean) != "daemon" {
			clean = filepath.Join(clean, "daemon")
		}
		for _, existing := range candidates {
			if strings.EqualFold(existing, clean) {
				return
			}
		}
		candidates = append(candidates, clean)
	}

	for _, key := range []string{"MINDFS_ANTIGRAVITY_DATA_DIR", "ANTIGRAVITY_APP_DATA_DIR"} {
		if v := strings.TrimSpace(env[key]); v != "" {
			addDir(v)
		} else if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			addDir(v)
		}
	}
	home, _ := os.UserHomeDir()
	if home != "" {
		// Prefer Antigravity CLI shared server directory first, then Desktop App fallback.
		addDir(filepath.Join(home, ".gemini", "antigravity-cli", "daemon"))
		addDir(filepath.Join(home, ".gemini", "antigravity", "daemon"))
	}
	return candidates
}

type daemonCandidate struct {
	info        daemonDiscoveryInfo
	modTime     time.Time
	isCLIServer bool
}

func scanDaemonDiscoveryCandidates(dirs []string, allowEphemeralPID int) []daemonCandidate {
	var out []daemonCandidate
	patterns := []string{cliServerDiscoveryFilename, "hub_*.json", "ls_*.json"}
	if allowEphemeralPID > 0 {
		patterns = append(patterns, "cli_*.json")
	}
	for _, dir := range dirs {
		for _, pattern := range patterns {
			matches, err := filepath.Glob(filepath.Join(dir, pattern))
			if err != nil {
				continue
			}
			for _, filePath := range matches {
				st, err := os.Lstat(filePath)
				if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > maxDaemonDiscoveryFileBytes {
					continue
				}
				raw, err := os.ReadFile(filePath)
				if err != nil {
					continue
				}
				var info daemonDiscoveryInfo
				if err := json.Unmarshal(raw, &info); err != nil {
					continue
				}
				base := filepath.Base(filePath)
				isCLI := base == cliServerDiscoveryFilename
				if !info.normalize(isCLI) {
					continue
				}
				// Never hijack an unrelated ephemeral `agy` TUI session's cli_*.json.
				if strings.HasPrefix(base, "cli_") && info.PID != allowEphemeralPID {
					continue
				}
				out = append(out, daemonCandidate{
					info:        info,
					modTime:     st.ModTime(),
					isCLIServer: isCLI,
				})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].isCLIServer != out[j].isCLIServer {
			return out[i].isCLIServer
		}
		return out[i].modTime.After(out[j].modTime)
	})
	return out
}

func discoverHealthyServer(ctx context.Context, dirs []string, preferPID int, fallbackToken string) (*serverInstance, bool) {
	return discoverHealthyServerMatching(ctx, dirs, preferPID, false, fallbackToken)
}

// discoverHealthyServerForPID probes only discovery files owned by pid. The
// managed ACP host must attach to its own embedded server; probing a healthy
// unrelated shared server on every poll would build a fresh client (and its
// HTTP transports) whose connections are leaked when the result is discarded.
func discoverHealthyServerForPID(ctx context.Context, dirs []string, pid int, fallbackToken string) (*serverInstance, bool) {
	if pid <= 0 {
		return nil, false
	}
	return discoverHealthyServerMatching(ctx, dirs, pid, true, fallbackToken)
}

func discoverHealthyServerMatching(ctx context.Context, dirs []string, preferPID int, requirePID bool, fallbackToken string) (*serverInstance, bool) {
	candidates := scanDaemonDiscoveryCandidates(dirs, preferPID)
	if requirePID {
		matches := candidates[:0]
		for _, cand := range candidates {
			if cand.info.PID == preferPID {
				matches = append(matches, cand)
			}
		}
		candidates = matches
	}
	if len(candidates) == 0 {
		return nil, false
	}
	if preferPID > 0 {
		sort.SliceStable(candidates, func(i, j int) bool {
			iMatch := candidates[i].info.PID == preferPID
			jMatch := candidates[j].info.PID == preferPID
			if iMatch != jMatch {
				return iMatch
			}
			return candidates[i].modTime.After(candidates[j].modTime)
		})
	}
	for _, cand := range candidates {
		if cand.info.PID > 0 && !isPIDAlive(cand.info.PID) {
			continue
		}
		token := cand.info.CSRFToken
		if token == "" {
			token = strings.TrimSpace(fallbackToken)
		}
		for _, baseURL := range cand.info.candidateURLs() {
			probeCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			client := NewClient(baseURL, token)
			err := client.GetStatus(probeCtx)
			cancel()
			if err == nil {
				return &serverInstance{
					client:        client,
					pid:           cand.info.PID,
					version:       cand.info.LSVersion,
					lastHealthyAt: time.Now(),
					models:        newModelCatalog(),
					commands:      newSlashCommandCatalog(),
				}, true
			}
			client.CloseIdleConnections()
		}
	}
	return nil, false
}

// discoveredAuthReady reports whether a discovered instance finished its OAuth
// setup. Builds that cannot answer GetAuthStatus count as ready.
func discoveredAuthReady(ctx context.Context, inst *serverInstance) bool {
	if inst == nil || inst.client == nil {
		return true
	}
	valid, err := inst.client.GetAuthStatus(ctx)
	if err != nil {
		return ctx.Err() == nil
	}
	return valid
}

func (r *Runtime) startManagedServer(ctx context.Context, opts OpenOptions, dirs []string) (*serverInstance, error) {
	if r != nil && r.startManagedFn != nil {
		return r.startManagedFn(ctx, opts, dirs)
	}
	command := strings.TrimSpace(opts.Command)
	if command == "" {
		command = "agy"
	}
	resolvedBin, err := exec.LookPath(command)
	if err != nil {
		return nil, fmt.Errorf("antigravity cli %q not found: %w", command, err)
	}

	// Respect explicit user overrides in agents.json.
	if len(opts.Args) > 0 {
		if argsContainACP(opts.Args) {
			return r.startManagedACPHost(ctx, resolvedBin, opts, dirs)
		}
		return r.startManagedServerRun(ctx, resolvedBin, opts, dirs)
	}

	// On Windows, agy 1.6.1 `agy server run` / `agy server start` can self-abort
	// 1-2s after boot on its internal auth status self-check ("unavailable:
	// unexpected EOF"). Hosting the embedded language_server through a single
	// shared `agy acp` process (warmed via read-only initialize + session/list)
	// avoids that crash, avoids cli-server.lock races, never opens a cloud
	// tunnel, and shuts down cleanly when stdin closes.
	if runtime.GOOS == "windows" || r.isServerRunFailed() {
		return r.startManagedACPHost(ctx, resolvedBin, opts, dirs)
	}

	inst, err := r.startManagedServerRun(ctx, resolvedBin, opts, dirs)
	if err == nil {
		return inst, nil
	}
	if ctx.Err() != nil {
		return nil, err
	}
	log.Printf("[antigravity/rpc] managed server run failed (%v); falling back to embedded acp host", err)
	r.markServerRunFailed()
	return r.startManagedACPHost(ctx, resolvedBin, opts, dirs)
}

func argsContainACP(args []string) bool {
	for _, a := range args {
		if strings.EqualFold(strings.TrimSpace(a), "acp") {
			return true
		}
	}
	return false
}

func (r *Runtime) startManagedServerRun(ctx context.Context, resolvedBin string, opts OpenOptions, dirs []string) (*serverInstance, error) {
	token, err := randomUUIDv4()
	if err != nil {
		return nil, fmt.Errorf("generate csrf token: %w", err)
	}

	args := buildServerArgs(opts.Args, token)
	proc, err := r.spawnServerProcess(resolvedBin, args, opts.Env, token)
	if err != nil {
		return nil, fmt.Errorf("start %s server: %w", resolvedBin, err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, managedServerStartTimeout)
	defer cancel()

	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	for {
		// Wait ONLY for shared discovery files (cli-server.json / hub_*.json /
		// ls_*.json) — never premature cli_<port>.json written before `agy server
		// run` completes its own auth self-check.
		if inst, ok := discoverHealthyServer(waitCtx, dirs, 0, token); ok {
			if !proc.exited() && (inst.pid == 0 || inst.pid == proc.pid) {
				inst.managed = proc
				if inst.pid == 0 {
					inst.pid = proc.pid
				}
			}
			return inst, nil
		}

		if proc.exited() {
			// Check one final time in case `agy server` handed off to a live shared server.
			if inst, ok := discoverHealthyServer(waitCtx, dirs, 0, token); ok {
				return inst, nil
			}
			out := sanitizeToken(proc.output.String(), token)
			proc.close()
			if out != "" {
				return nil, fmt.Errorf("antigravity server exited before becoming ready (%v): %s", proc.waitErr, out)
			}
			return nil, fmt.Errorf("antigravity server exited before becoming ready: %v", proc.waitErr)
		}

		select {
		case <-waitCtx.Done():
			out := sanitizeToken(proc.output.String(), token)
			proc.close()
			if out != "" {
				return nil, fmt.Errorf("timed out waiting for antigravity server: %w (output: %s)", waitCtx.Err(), out)
			}
			return nil, fmt.Errorf("timed out waiting for antigravity server: %w", waitCtx.Err())
		case <-ticker.C:
		}
	}
}

// startManagedACPHost launches a single shared `agy acp` process with hidden
// console flags, keeps its stdin pipe open, and sends read-only ACP `initialize`
// + `session/list` requests so the embedded LanguageServerService starts and
// publishes its `cli_<port>.json` discovery file for our PID.
func (r *Runtime) startManagedACPHost(ctx context.Context, resolvedBin string, opts OpenOptions, dirs []string) (*serverInstance, error) {
	args := []string{"acp"}
	if len(opts.Args) > 0 {
		args = append([]string(nil), opts.Args...)
	}

	cmd := exec.Command(resolvedBin, args...)
	configureManagedCommand(cmd)
	if len(opts.Env) > 0 {
		env := os.Environ()
		for k, v := range opts.Env {
			if strings.TrimSpace(k) == "" {
				continue
			}
			env = append(env, k+"="+v)
		}
		cmd.Env = env
	}

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("open antigravity acp stdin: %w", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinPipe.Close()
		return nil, fmt.Errorf("open antigravity acp stdout: %w", err)
	}
	stderrBuf := newTailBuffer(4096)
	cmd.Stderr = stderrBuf

	tree, err := r.startProcess(cmd)
	if err != nil {
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		return nil, fmt.Errorf("start antigravity acp host: %w", err)
	}

	proc := &managedServerProcess{
		cmd:      cmd,
		tree:     tree,
		stdin:    stdinPipe,
		pid:      cmd.Process.Pid,
		waitDone: make(chan struct{}),
		output:   stderrBuf,
	}
	go func() {
		proc.waitErr = cmd.Wait()
		close(proc.waitDone)
	}()

	// Drain stdout continuously so agy acp can never block on a full pipe, while
	// capturing the initial handshake responses for id=1 and id=2.
	initRespCh := make(chan string, 1)
	listRespCh := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdoutPipe)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var envelope struct {
				ID json.RawMessage `json:"id"`
			}
			if json.Unmarshal([]byte(line), &envelope) != nil {
				continue
			}
			switch strings.TrimSpace(string(envelope.ID)) {
			case "1":
				select {
				case initRespCh <- line:
				default:
				}
			case "2":
				select {
				case listRespCh <- line:
				default:
				}
			}
		}
	}()

	waitCtx, cancel := context.WithTimeout(ctx, managedServerStartTimeout)
	defer cancel()

	// 1. ACP initialize handshake.
	initReq := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{},"clientInfo":{"name":"mindfs","version":"1.0"}}}` + "\n"
	if _, err := io.WriteString(stdinPipe, initReq); err != nil {
		proc.close()
		return nil, fmt.Errorf("write antigravity acp initialize: %w", err)
	}
	select {
	case <-initRespCh:
	case <-proc.waitDone:
		out := proc.output.String()
		proc.close()
		if out != "" {
			return nil, fmt.Errorf("antigravity acp host exited during initialize (%v): %s", proc.waitErr, out)
		}
		return nil, fmt.Errorf("antigravity acp host exited during initialize: %v", proc.waitErr)
	case <-waitCtx.Done():
		proc.close()
		return nil, fmt.Errorf("timed out waiting for antigravity acp initialize: %w", waitCtx.Err())
	}

	// 2. Read-only session/list triggers embedded language_server boot without
	// creating any dummy conversation.
	cwd := strings.TrimSpace(opts.RootPath)
	if cwd == "" {
		cwd = os.TempDir()
	}
	listPayload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "session/list",
		"params": map[string]any{
			"cwd": cwd,
		},
	})
	if err != nil {
		proc.close()
		return nil, fmt.Errorf("marshal antigravity acp session/list: %w", err)
	}
	if _, err := stdinPipe.Write(append(listPayload, '\n')); err != nil {
		proc.close()
		return nil, fmt.Errorf("write antigravity acp session/list: %w", err)
	}

	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()

	var listErrMsg string
	authPending := false
	for {
		if inst, ok := discoverHealthyServerForPID(waitCtx, dirs, proc.pid, ""); ok {
			if discoveredAuthReady(waitCtx, inst) {
				inst.managed = proc
				return inst, nil
			}
			authPending = true
			inst.client.CloseIdleConnections()
		}

		select {
		case rawListResp := <-listRespCh:
			if msg := extractACPJSONRPCError(rawListResp); msg != "" {
				listErrMsg = msg
				// If discovery is already ready and authenticated, allow attaching;
				// otherwise fail fast when authentication is missing instead of
				// waiting out the full timeout.
				if inst, ok := discoverHealthyServerForPID(waitCtx, dirs, proc.pid, ""); ok {
					if discoveredAuthReady(waitCtx, inst) {
						inst.managed = proc
						return inst, nil
					}
					inst.client.CloseIdleConnections()
				}
				lower := strings.ToLower(msg)
				if strings.Contains(lower, "auth") || strings.Contains(lower, "login") || strings.Contains(lower, "sign in") {
					proc.close()
					return nil, fmt.Errorf("antigravity authentication required (%s); run `agy login` to sign in", msg)
				}
			}
		default:
		}

		if proc.exited() {
			out := proc.output.String()
			proc.close()
			if out != "" {
				return nil, fmt.Errorf("antigravity acp host exited before becoming ready (%v): %s", proc.waitErr, out)
			}
			return nil, fmt.Errorf("antigravity acp host exited before becoming ready: %v", proc.waitErr)
		}

		select {
		case <-waitCtx.Done():
			out := proc.output.String()
			proc.close()
			if authPending {
				if out != "" {
					return nil, fmt.Errorf("timed out waiting for antigravity authentication: %w (run `agy login` to sign in; output: %s)", waitCtx.Err(), out)
				}
				return nil, fmt.Errorf("timed out waiting for antigravity authentication: %w (run `agy login` to sign in)", waitCtx.Err())
			}
			if listErrMsg != "" {
				return nil, fmt.Errorf("timed out waiting for antigravity embedded server: %w (%s)", waitCtx.Err(), listErrMsg)
			}
			if out != "" {
				return nil, fmt.Errorf("timed out waiting for antigravity embedded server: %w (output: %s)", waitCtx.Err(), out)
			}
			return nil, fmt.Errorf("timed out waiting for antigravity embedded server: %w", waitCtx.Err())
		case <-ticker.C:
		}
	}
}

func extractACPJSONRPCError(line string) string {
	var parsed struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(line), &parsed) != nil || parsed.Error == nil {
		return ""
	}
	return strings.TrimSpace(parsed.Error.Message)
}

func buildServerArgs(configured []string, csrfToken string) []string {
	if len(configured) > 0 {
		out := make([]string, 0, len(configured)+1)
		hasCSRF := false
		for _, a := range configured {
			if strings.Contains(a, "csrf_token") {
				hasCSRF = true
			}
			out = append(out, a)
		}
		if !hasCSRF && csrfToken != "" {
			return append([]string{"--csrf_token=" + csrfToken}, out...)
		}
		return out
	}
	return []string{"--csrf_token=" + csrfToken, "server", "run"}
}

func (r *Runtime) spawnServerProcess(binaryPath string, args []string, extraEnv map[string]string, token string) (*managedServerProcess, error) {
	cmd := exec.Command(binaryPath, args...)
	configureManagedCommand(cmd)
	if len(extraEnv) > 0 {
		env := os.Environ()
		for k, v := range extraEnv {
			if strings.TrimSpace(k) == "" {
				continue
			}
			env = append(env, k+"="+v)
		}
		cmd.Env = env
	}
	out := newTailBuffer(4096)
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.Stdin = nil

	tree, err := r.startProcess(cmd)
	if err != nil {
		return nil, err
	}
	proc := &managedServerProcess{
		cmd:      cmd,
		tree:     tree,
		pid:      cmd.Process.Pid,
		token:    token,
		waitDone: make(chan struct{}),
		output:   out,
	}
	go func() {
		proc.waitErr = cmd.Wait()
		close(proc.waitDone)
	}()
	return proc, nil
}

func randomUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func sanitizeToken(text, token string) string {
	if token == "" || text == "" {
		return text
	}
	return strings.ReplaceAll(text, token, "[redacted]")
}

func normalizeAgentKey(agentName string) string {
	trimmed := strings.ToLower(strings.TrimSpace(agentName))
	if trimmed == "" {
		return "antigravity"
	}
	return trimmed
}
