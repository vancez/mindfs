package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/agent/acp"
	"mindfs/server/internal/agent/antigravity"
)

const (
	antigravityQuotaCacheTTL = 45 * time.Second
	antigravityQuotaTimeout  = 25 * time.Second
)

type AntigravityQuotaBucket struct {
	ID                string  `json:"id,omitempty"`
	Name              string  `json:"name,omitempty"`
	Description       string  `json:"description,omitempty"`
	Window            string  `json:"window,omitempty"`
	RemainingFraction float64 `json:"remaining_fraction"`
	RemainingPercent  int     `json:"remaining_percent"`
	ResetTime         string  `json:"reset_time,omitempty"`
	ResetsAt          int64   `json:"resets_at,omitempty"`
}

type AntigravityQuotaGroup struct {
	Name        string                   `json:"name"`
	Description string                   `json:"description,omitempty"`
	Buckets     []AntigravityQuotaBucket `json:"buckets,omitempty"`
}

type AntigravityQuotaStatus struct {
	Available   bool                    `json:"available"`
	Description string                  `json:"description,omitempty"`
	Groups      []AntigravityQuotaGroup `json:"groups,omitempty"`
	FetchedAt   int64                   `json:"fetched_at,omitempty"`
}

type antigravityQuotaCacheEntry struct {
	status    AntigravityQuotaStatus
	fetchedAt time.Time
}

type antigravityQuotaCall struct {
	done   chan struct{}
	status AntigravityQuotaStatus
	err    error
}

type antigravityQuotaStore struct {
	mu          sync.Mutex
	cache       map[string]antigravityQuotaCacheEntry
	inFlight    map[string]*antigravityQuotaCall
	now         func() time.Time
	runRPCQuota func(ctx context.Context, opts antigravity.OpenOptions) (antigravity.QuotaStatus, error)
	runACPUsage func(ctx context.Context, opts acp.OpenOptions) (string, bool, error)
	runCmd      func(ctx context.Context, command string, args []string, env map[string]string) ([]byte, []byte, error)
}

func newAntigravityQuotaStore() *antigravityQuotaStore {
	return &antigravityQuotaStore{
		cache:    make(map[string]antigravityQuotaCacheEntry),
		inFlight: make(map[string]*antigravityQuotaCall),
		now:      time.Now,
		runCmd:   acp.RunCommand,
	}
}

func (s *antigravityQuotaStore) invalidate(agentName string) {
	if s == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(agentName))
	s.mu.Lock()
	defer s.mu.Unlock()
	if key == "" {
		clear(s.cache)
		return
	}
	delete(s.cache, key)
}

func (p *Pool) AntigravityQuota(ctx context.Context, agentName string, forceRefresh bool) (AntigravityQuotaStatus, error) {
	if p == nil {
		return AntigravityQuotaStatus{}, errors.New("agent pool not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		agentName = "antigravity"
	}

	opts, protocol, err := p.antigravityOpenOptions(agentName)
	if err != nil {
		return AntigravityQuotaStatus{}, err
	}

	store := p.antigravityQuota
	if store == nil {
		return AntigravityQuotaStatus{}, errors.New("antigravity quota store not initialized")
	}

	key := strings.ToLower(agentName)
	nowFn := store.now
	if nowFn == nil {
		nowFn = time.Now
	}

	store.mu.Lock()
	if !forceRefresh {
		if entry, ok := store.cache[key]; ok && nowFn().Sub(entry.fetchedAt) < antigravityQuotaCacheTTL {
			status := cloneAntigravityQuotaStatus(entry.status)
			store.mu.Unlock()
			return status, nil
		}
	}

	call, existing := store.inFlight[key]
	if !existing {
		call = &antigravityQuotaCall{done: make(chan struct{})}
		store.inFlight[key] = call
		rpcRunner := store.runRPCQuota
		if rpcRunner == nil && protocol == ProtocolAntigravityRPC && p.antigravity != nil {
			rpcRunner = p.antigravity.FetchQuota
		}
		acpRunner := store.runACPUsage
		if acpRunner == nil && protocol == ProtocolACP && p.acp != nil {
			acpRunner = p.acp.RunUsageCommand
		}
		cmdRunner := store.runCmd
		if cmdRunner == nil {
			cmdRunner = acp.RunCommand
		}
		parentCtx := p.Context()
		go func() {
			runCtx, cancel := context.WithTimeout(parentCtx, antigravityQuotaTimeout)
			defer cancel()

			status, fetchErr := fetchAntigravityQuotaWithRPC(runCtx, opts, nowFn, rpcRunner, acpRunner, cmdRunner)

			store.mu.Lock()
			if fetchErr == nil {
				store.cache[key] = antigravityQuotaCacheEntry{
					status:    cloneAntigravityQuotaStatus(status),
					fetchedAt: nowFn(),
				}
			}
			call.status = status
			call.err = fetchErr
			if store.inFlight[key] == call {
				delete(store.inFlight, key)
			}
			close(call.done)
			store.mu.Unlock()
		}()
	}
	store.mu.Unlock()

	select {
	case <-ctx.Done():
		return AntigravityQuotaStatus{}, ctx.Err()
	case <-call.done:
		return cloneAntigravityQuotaStatus(call.status), call.err
	}
}

func fetchAntigravityQuotaWithRPC(
	ctx context.Context,
	opts acp.OpenOptions,
	nowFn func() time.Time,
	rpcRunner func(ctx context.Context, opts antigravity.OpenOptions) (antigravity.QuotaStatus, error),
	acpRunner func(ctx context.Context, opts acp.OpenOptions) (string, bool, error),
	cmdRunner func(ctx context.Context, command string, args []string, env map[string]string) ([]byte, []byte, error),
) (AntigravityQuotaStatus, error) {
	if rpcRunner != nil {
		if q, err := rpcRunner(ctx, antigravity.OpenOptions{
			AgentName: opts.AgentName,
			Command:   opts.Command,
			Args:      append([]string(nil), opts.Args...),
			Env:       cloneEnv(opts.Env),
		}); err == nil && q.Available {
			return convertAntigravityRPCQuota(q), nil
		}
	}
	return fetchAntigravityQuota(ctx, opts, nowFn, acpRunner, cmdRunner)
}

func convertAntigravityRPCQuota(in antigravity.QuotaStatus) AntigravityQuotaStatus {
	out := AntigravityQuotaStatus{
		Available:   in.Available,
		Description: in.Description,
		FetchedAt:   in.FetchedAt,
	}
	if len(in.Groups) == 0 {
		return out
	}
	out.Groups = make([]AntigravityQuotaGroup, 0, len(in.Groups))
	for _, g := range in.Groups {
		buckets := make([]AntigravityQuotaBucket, 0, len(g.Buckets))
		for _, b := range g.Buckets {
			buckets = append(buckets, AntigravityQuotaBucket{
				ID:                b.ID,
				Name:              b.Name,
				Description:       b.Description,
				Window:            b.Window,
				RemainingFraction: b.RemainingFraction,
				RemainingPercent:  b.RemainingPercent,
				ResetTime:         b.ResetTime,
				ResetsAt:          b.ResetsAt,
			})
		}
		out.Groups = append(out.Groups, AntigravityQuotaGroup{
			Name:        g.Name,
			Description: g.Description,
			Buckets:     buckets,
		})
	}
	return out
}

func fetchAntigravityQuota(
	ctx context.Context,
	opts acp.OpenOptions,
	nowFn func() time.Time,
	acpRunner func(ctx context.Context, opts acp.OpenOptions) (string, bool, error),
	cmdRunner func(ctx context.Context, command string, args []string, env map[string]string) ([]byte, []byte, error),
) (AntigravityQuotaStatus, error) {
	// Prefer querying "/usage" over the shared long-lived ACP process. This
	// avoids spawning a fresh `agy usage --json` subprocess (and its MCP
	// servers) on every refresh, cutting latency from ~8s to <1s and preventing
	// Windows subprocess console flashes.
	if acpRunner != nil {
		if markdown, supported, err := acpRunner(ctx, opts); err == nil && supported {
			if status, parseErr := parseAntigravityUsageMarkdown(markdown, nowFn()); parseErr == nil {
				return status, nil
			}
		}
	}

	stdout, stderr, runErr := cmdRunner(ctx, opts.Command, []string{"usage", "--json"}, opts.Env)
	if runErr != nil {
		return AntigravityQuotaStatus{}, formatAntigravityQuotaCommandError(runErr, stdout, stderr)
	}
	return parseAntigravityQuotaOutput(stdout, nowFn())
}

func (p *Pool) antigravityOpenOptions(agentName string) (acp.OpenOptions, Protocol, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return acp.OpenOptions{}, "", errors.New("agent pool closed")
	}
	def, ok := p.cfg.GetAgent(agentName)
	if !ok {
		return acp.OpenOptions{}, "", errors.New("agent not configured: " + agentName)
	}
	if !isAntigravityAgent(agentName, def) {
		return acp.OpenOptions{}, "", errors.New("agent does not support antigravity quota: " + agentName)
	}
	protocol := def.Protocol
	if protocol == "" {
		protocol = DefaultProtocol(agentName)
	}
	command := strings.TrimSpace(def.Command)
	if command == "" {
		command = "agy"
	}
	cwd := def.ResolveCwd(os.TempDir())
	if strings.TrimSpace(cwd) == "" {
		cwd = os.TempDir()
	}
	return acp.OpenOptions{
		AgentName: agentName,
		Command:   command,
		Args:      def.BuildArgs(cwd),
		Env:       cloneEnv(def.Env),
		Cwd:       cwd,
	}, protocol, nil
}

func isAntigravityAgent(agentName string, def Definition) bool {
	if strings.EqualFold(strings.TrimSpace(agentName), "antigravity") {
		return true
	}
	base := filepath.Base(strings.ReplaceAll(strings.TrimSpace(def.Command), "\\", "/"))
	base = strings.TrimSuffix(strings.ToLower(base), strings.ToLower(filepath.Ext(base)))
	return base == "agy"
}

var (
	antigravityMarkdownGroupPattern  = regexp.MustCompile(`^-\s+\*\*(.+?)\*\*\s*$`)
	antigravityMarkdownBucketPattern = regexp.MustCompile(`^-\s+(.+?):\s+(\d+(?:\.\d+)?)%(?:\s*\(resets\s+(.+?)\))?\s*$`)
)

func parseAntigravityUsageMarkdown(markdown string, now time.Time) (AntigravityQuotaStatus, error) {
	trimmed := strings.TrimSpace(markdown)
	if trimmed == "" {
		return AntigravityQuotaStatus{}, errors.New("empty /usage output")
	}

	result := AntigravityQuotaStatus{
		FetchedAt: now.Unix(),
	}

	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	inQuotaSection := false
	sawQuotaHeading := false
	var groups []AntigravityQuotaGroup
	currentGroupIdx := -1

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			heading := strings.TrimSpace(strings.TrimLeft(line, "#"))
			if strings.EqualFold(heading, "Quota") {
				inQuotaSection = true
				sawQuotaHeading = true
				currentGroupIdx = -1
			} else if inQuotaSection {
				inQuotaSection = false
			}
			continue
		}
		if !inQuotaSection {
			continue
		}

		if match := antigravityMarkdownGroupPattern.FindStringSubmatch(line); len(match) == 2 {
			groups = append(groups, AntigravityQuotaGroup{
				Name: strings.TrimSpace(match[1]),
			})
			currentGroupIdx = len(groups) - 1
			continue
		}

		if currentGroupIdx >= 0 {
			if match := antigravityMarkdownBucketPattern.FindStringSubmatch(line); len(match) >= 3 {
				name := strings.TrimSpace(match[1])
				percentFloat, err := strconv.ParseFloat(strings.TrimSpace(match[2]), 64)
				if err != nil {
					continue
				}
				if percentFloat < 0 {
					percentFloat = 0
				} else if percentFloat > 100 {
					percentFloat = 100
				}
				percent := int(math.Round(percentFloat))
				window := inferAntigravityQuotaWindow(name)
				resetText := ""
				if len(match) >= 4 {
					resetText = strings.TrimSpace(match[3])
				}
				resetsAt := parseAntigravityResetTimestamp(resetText, now.Location())
				resetISO := resetText
				if resetsAt > 0 {
					resetISO = time.Unix(resetsAt, 0).UTC().Format(time.RFC3339)
				}
				groupName := groups[currentGroupIdx].Name
				groups[currentGroupIdx].Buckets = append(groups[currentGroupIdx].Buckets, AntigravityQuotaBucket{
					ID:                inferAntigravityBucketID(groupName, window, name),
					Name:              name,
					Window:            window,
					RemainingFraction: percentFloat / 100.0,
					RemainingPercent:  percent,
					ResetTime:         resetISO,
					ResetsAt:          resetsAt,
				})
			}
		}
	}

	filtered := make([]AntigravityQuotaGroup, 0, len(groups))
	for _, group := range groups {
		if len(group.Buckets) > 0 {
			filtered = append(filtered, group)
		}
	}
	if len(filtered) > 0 {
		result.Available = true
		result.Groups = filtered
		return result, nil
	}
	if sawQuotaHeading {
		return result, nil
	}
	return AntigravityQuotaStatus{}, errors.New("quota section not found in /usage output")
}

func inferAntigravityQuotaWindow(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.Contains(lower, "five hour") || strings.Contains(lower, "5-hour") || strings.Contains(lower, "5 hour") || strings.Contains(lower, "5h"):
		return "5h"
	case strings.Contains(lower, "weekly") || strings.Contains(lower, "week"):
		return "weekly"
	default:
		return ""
	}
}

func inferAntigravityBucketID(groupName, window, bucketName string) string {
	lowerGroup := strings.ToLower(strings.TrimSpace(groupName))
	prefix := "quota"
	switch {
	case strings.Contains(lowerGroup, "gemini"):
		prefix = "gemini"
	case strings.Contains(lowerGroup, "claude") || strings.Contains(lowerGroup, "gpt"):
		prefix = "3p"
	}
	suffix := window
	if suffix == "" {
		suffix = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(bucketName), " ", "-"))
	}
	return prefix + "-" + suffix
}

func parseAntigravityResetTimestamp(raw string, localLoc *time.Location) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if localLoc == nil {
		localLoc = time.Local
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed.Unix()
		}
	}
	fields := strings.Fields(raw)
	if len(fields) >= 2 {
		dateTimePart := fields[0] + " " + fields[1]
		for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04"} {
			if len(fields) >= 3 {
				tzToken := strings.ToUpper(strings.TrimSpace(fields[2]))
				if tzToken == "UTC" || tzToken == "GMT" || tzToken == "Z" {
					if parsed, err := time.ParseInLocation(layout, dateTimePart, time.UTC); err == nil {
						return parsed.Unix()
					}
				}
				if parsed, err := time.ParseInLocation(layout+" MST", dateTimePart+" "+fields[2], localLoc); err == nil {
					// Go creates a zero-offset synthetic zone when MST doesn't
					// match localLoc's abbreviation; fall back to localLoc
					// because `agy acp` renders reset timestamps in local time.
					_, offset := parsed.Zone()
					_, localOffset := time.Now().In(localLoc).Zone()
					if offset == localOffset {
						return parsed.Unix()
					}
				}
			}
			if parsed, err := time.ParseInLocation(layout, dateTimePart, localLoc); err == nil {
				return parsed.Unix()
			}
		}
	}
	return 0
}

type rawAntigravityUsageResponse struct {
	Status   string `json:"status"`
	Response string `json:"response"`
	Error    string `json:"error"`
	Command  *struct {
		Name string `json:"name"`
		Data *struct {
			Description string `json:"description"`
			Groups      []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Buckets     []struct {
					ID                string  `json:"id"`
					Name              string  `json:"name"`
					Description       string  `json:"description"`
					Window            string  `json:"window"`
					RemainingFraction float64 `json:"remaining_fraction"`
					ResetTime         string  `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

func parseAntigravityQuotaOutput(stdout []byte, now time.Time) (AntigravityQuotaStatus, error) {
	payload, err := extractJSONObjectBytes(stdout)
	if err != nil {
		return AntigravityQuotaStatus{}, fmt.Errorf("parse agy usage output: %w", err)
	}
	var raw rawAntigravityUsageResponse
	if err := json.Unmarshal(payload, &raw); err != nil {
		return AntigravityQuotaStatus{}, fmt.Errorf("decode agy usage json: %w", err)
	}
	if status := strings.TrimSpace(raw.Status); status != "" && !strings.EqualFold(status, "SUCCESS") {
		detail := firstNonEmptyString(raw.Error, raw.Response, status)
		return AntigravityQuotaStatus{}, errors.New(detail)
	}

	result := AntigravityQuotaStatus{
		FetchedAt: now.Unix(),
	}
	if raw.Command == nil || raw.Command.Data == nil {
		return result, nil
	}

	result.Description = strings.TrimSpace(raw.Command.Data.Description)
	groups := make([]AntigravityQuotaGroup, 0, len(raw.Command.Data.Groups))
	for _, rawGroup := range raw.Command.Data.Groups {
		buckets := make([]AntigravityQuotaBucket, 0, len(rawGroup.Buckets))
		for _, rawBucket := range rawGroup.Buckets {
			fraction := rawBucket.RemainingFraction
			if math.IsNaN(fraction) || math.IsInf(fraction, 0) {
				fraction = 0
			}
			if fraction < 0 {
				fraction = 0
			} else if fraction > 1 {
				fraction = 1
			}
			resetTime := strings.TrimSpace(rawBucket.ResetTime)
			resetsAt := parseAntigravityResetTimestamp(resetTime, now.Location())
			buckets = append(buckets, AntigravityQuotaBucket{
				ID:                strings.TrimSpace(rawBucket.ID),
				Name:              strings.TrimSpace(rawBucket.Name),
				Description:       strings.TrimSpace(rawBucket.Description),
				Window:            strings.TrimSpace(rawBucket.Window),
				RemainingFraction: fraction,
				RemainingPercent:  int(math.Round(fraction * 100)),
				ResetTime:         resetTime,
				ResetsAt:          resetsAt,
			})
		}
		if len(buckets) == 0 {
			continue
		}
		groups = append(groups, AntigravityQuotaGroup{
			Name:        strings.TrimSpace(rawGroup.Name),
			Description: strings.TrimSpace(rawGroup.Description),
			Buckets:     buckets,
		})
	}
	if len(groups) > 0 {
		result.Available = true
		result.Groups = groups
	}
	return result, nil
}

func extractJSONObjectBytes(stdout []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 {
		return nil, errors.New("empty output")
	}
	if json.Valid(trimmed) {
		return trimmed, nil
	}
	lines := bytes.Split(trimmed, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		candidate := bytes.TrimSpace(lines[i])
		if len(candidate) > 0 && candidate[0] == '{' && json.Valid(candidate) {
			return candidate, nil
		}
	}
	start := bytes.IndexByte(trimmed, '{')
	end := bytes.LastIndexByte(trimmed, '}')
	if start >= 0 && end > start {
		candidate := bytes.TrimSpace(trimmed[start : end+1])
		if json.Valid(candidate) {
			return candidate, nil
		}
	}
	return nil, errors.New("no valid JSON object found")
}

func formatAntigravityQuotaCommandError(err error, stdout, stderr []byte) error {
	if payload, extractErr := extractJSONObjectBytes(stdout); extractErr == nil {
		var raw rawAntigravityUsageResponse
		if json.Unmarshal(payload, &raw) == nil {
			if msg := firstNonEmptyString(raw.Error, raw.Response); msg != "" {
				return errors.New(msg)
			}
		}
	}
	if msg := strings.TrimSpace(string(stderr)); msg != "" {
		return fmt.Errorf("%s (%w)", msg, err)
	}
	if msg := strings.TrimSpace(string(stdout)); msg != "" {
		return fmt.Errorf("%s (%w)", msg, err)
	}
	return err
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func cloneAntigravityQuotaStatus(in AntigravityQuotaStatus) AntigravityQuotaStatus {
	out := in
	if len(in.Groups) == 0 {
		out.Groups = nil
		return out
	}
	out.Groups = make([]AntigravityQuotaGroup, len(in.Groups))
	for i, group := range in.Groups {
		clonedGroup := group
		if len(group.Buckets) > 0 {
			clonedGroup.Buckets = append([]AntigravityQuotaBucket(nil), group.Buckets...)
		} else {
			clonedGroup.Buckets = nil
		}
		out.Groups[i] = clonedGroup
	}
	return out
}
