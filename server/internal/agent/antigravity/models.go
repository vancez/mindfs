package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	types "mindfs/server/internal/agent/types"
)

const (
	modelCatalogTTL   = 5 * time.Minute
	commandCatalogTTL = 2 * time.Minute
)

// modelAuthWaitBudget bounds how long a model refresh waits for a freshly
// spawned `agy acp` host to finish OAuth. Cold starts typically take 1.5-5s,
// occasionally up to ~17s when the OAuth token also needs a network refresh.
// modelRefreshBackoff spans ~16s so retries outlast agy's ~10s negative cache
// on transient startup network failures (e.g. proxy not yet ready).
var (
	modelAuthPollInterval = 200 * time.Millisecond
	modelAuthWaitBudget   = 20 * time.Second
	modelRefreshBackoff   = []time.Duration{
		0,
		300 * time.Millisecond,
		600 * time.Millisecond,
		1200 * time.Millisecond,
		2000 * time.Millisecond,
		3000 * time.Millisecond,
		4000 * time.Millisecond,
		5000 * time.Millisecond,
	}
)

// flexInt64 unmarshals JSON numbers that may arrive either as numbers or strings (proto3 int64).
type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(b []byte) error {
	trimmed := strings.TrimSpace(string(b))
	if trimmed == "" || trimmed == "null" {
		*f = 0
		return nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*f = 0
			return nil
		}
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			if fv, ferr := strconv.ParseFloat(s, 64); ferr == nil {
				*f = flexInt64(fv)
				return nil
			}
			return err
		}
		*f = flexInt64(v)
		return nil
	}
	var v int64
	if err := json.Unmarshal(b, &v); err == nil {
		*f = flexInt64(v)
		return nil
	}
	var fv float64
	if err := json.Unmarshal(b, &fv); err != nil {
		return err
	}
	*f = flexInt64(fv)
	return nil
}

type upstreamQuotaInfo struct {
	RemainingFraction *float64 `json:"remainingFraction"`
	ResetTime         string   `json:"resetTime"`
}

type upstreamModel struct {
	DisplayName    string             `json:"displayName"`
	Model          string             `json:"model"`
	ModelProvider  string             `json:"modelProvider"`
	Recommended    bool               `json:"recommended"`
	IsInternal     bool               `json:"isInternal"`
	Disabled       bool               `json:"disabled"`
	SupportsImages bool               `json:"supportsImages"`
	Thinking       bool               `json:"supportsThinking"`
	TagTitle       string             `json:"tagTitle"`
	MaxTokens      flexInt64          `json:"maxTokens"`
	QuotaInfo      *upstreamQuotaInfo `json:"quotaInfo,omitempty"`
}

type modelEntry struct {
	ID          string
	Name        string
	Enum        string
	Provider    string
	MaxTokens   int64
	Thinking    bool
	Description string
	QuotaInfo   *upstreamQuotaInfo
}

type modelCatalog struct {
	mu           sync.RWMutex
	fetchedAt    time.Time
	curated      []modelEntry
	defaultID    string
	byID         map[string]modelEntry
	byName       map[string]modelEntry
	byEnum       map[string]modelEntry
	familyEffort map[string]map[string]modelEntry // base family -> effort -> entry
}

func newModelCatalog() *modelCatalog {
	return &modelCatalog{
		byID:         make(map[string]modelEntry),
		byName:       make(map[string]modelEntry),
		byEnum:       make(map[string]modelEntry),
		familyEffort: make(map[string]map[string]modelEntry),
	}
}

var (
	trailingEffortRe      = regexp.MustCompile(`(?i)-(none|minimal|low|medium|high|xhigh|extra-high|max|ultra)$`)
	trailingParenEffortRe = regexp.MustCompile(`(?i)\s*\((none|minimal|min|low|medium|med|high|xhigh|extra|extra[\s\-]+high|max|ultra)\)\s*$`)
)

func stripTrailingParenEffort(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	stripped := strings.TrimSpace(trailingParenEffortRe.ReplaceAllString(trimmed, ""))
	if stripped == "" {
		return trimmed
	}
	return stripped
}

func splitModelFamilyEffort(id string) (family, effort string, ok bool) {
	lower := strings.ToLower(strings.TrimSpace(id))
	m := trailingEffortRe.FindStringSubmatchIndex(lower)
	if len(m) < 4 {
		return lower, "", false
	}
	family = lower[:m[0]]
	effort = normalizeEffortName(lower[m[2]:m[3]])
	if family == "" || effort == "" {
		return lower, "", false
	}
	return family, effort, true
}

func normalizeEffortName(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "none":
		return "none"
	case "minimal", "min":
		return "minimal"
	case "low":
		return "low"
	case "medium", "med":
		return "medium"
	case "high":
		return "high"
	case "xhigh", "extra-high", "extra_high", "extra":
		return "xhigh"
	case "max":
		return "max"
	case "ultra":
		return "ultra"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func effortOrder(e string) int {
	switch normalizeEffortName(e) {
	case "none":
		return 0
	case "minimal":
		return 1
	case "low":
		return 2
	case "medium":
		return 3
	case "high":
		return 4
	case "xhigh":
		return 5
	case "max":
		return 6
	case "ultra":
		return 7
	default:
		return 99
	}
}

func (c *modelCatalog) ensureFresh(ctx context.Context, client *Client) error {
	if c == nil || client == nil {
		return errors.New("model catalog not initialized")
	}
	c.mu.RLock()
	fresh := len(c.curated) > 0 && time.Since(c.fetchedAt) < modelCatalogTTL
	c.mu.RUnlock()
	if fresh {
		return nil
	}
	return c.refresh(ctx, client)
}

type availableModelsPayload struct {
	Models              map[string]upstreamModel `json:"models"`
	DefaultAgentModelID string                   `json:"defaultAgentModelId"`
	AgentModelSorts     []struct {
		DisplayName string `json:"displayName"`
		Groups      []struct {
			ModelIDs []string `json:"modelIds"`
		} `json:"groups"`
	} `json:"agentModelSorts"`
}

// waitForValidAuth blocks until the server reports a valid Antigravity OAuth
// session. A freshly spawned `agy acp` host answers GetStatus (and publishes
// its discovery file) several seconds before its OAuth setup completes, and
// GetAvailableModels returns an empty model map during that window, so waiting
// for auth beats burning through fetch retries. Builds that cannot report auth
// state fall through to the fetch retries.
func waitForValidAuth(ctx context.Context, client *Client) error {
	deadline := time.Now().Add(modelAuthWaitBudget)
	for {
		valid, err := client.GetAuthStatus(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return nil
		}
		if valid {
			return nil
		}
		if !time.Now().Before(deadline) {
			return errors.New("antigravity authentication is not ready; run `agy login` to sign in")
		}
		timer := time.NewTimer(modelAuthPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (c *modelCatalog) refresh(ctx context.Context, client *Client) error {
	if err := waitForValidAuth(ctx, client); err != nil {
		return err
	}
	var lastErr error
	// Auth is valid here; these retries cover both the short gap until the
	// server starts serving the model list and agy's ~10s failure cache window
	// after a transient startup network error.
	backoff := modelRefreshBackoff
	if len(backoff) == 0 {
		backoff = []time.Duration{0}
	}
	for attempt, delay := range backoff {
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		rawModels, curatedIDs, defaultID, err := fetchModelsFromUpstream(ctx, client)
		if err != nil {
			lastErr = err
		}
		if len(rawModels) > 0 {
			if c.populate(rawModels, curatedIDs, defaultID) > 0 {
				return nil
			}
			lastErr = errors.New("antigravity returned no selectable models")
		} else if err == nil {
			lastErr = errors.New("antigravity returned empty model list")
		}
		if attempt < len(backoff)-1 {
			log.Printf("[antigravity/rpc] models.refresh attempt=%d empty/failed (%v); retrying", attempt+1, lastErr)
		}
	}
	if lastErr == nil {
		lastErr = errors.New("antigravity returned no available models")
	}
	return lastErr
}

func fetchModelsFromUpstream(ctx context.Context, client *Client) (map[string]upstreamModel, []string, string, error) {
	// 1. Primary: GetAvailableModels (supports both wrapped `response` and top-level payloads).
	var parsed struct {
		Response            *availableModelsPayload  `json:"response"`
		Models              map[string]upstreamModel `json:"models"`
		DefaultAgentModelID string                   `json:"defaultAgentModelId"`
		AgentModelSorts     []struct {
			DisplayName string `json:"displayName"`
			Groups      []struct {
				ModelIDs []string `json:"modelIds"`
			} `json:"groups"`
		} `json:"agentModelSorts"`
	}
	var primaryErr error
	if err := client.CallUnary(ctx, "GetAvailableModels", nil, &parsed); err != nil {
		primaryErr = err
	} else {
		payload := availableModelsPayload{
			Models:              parsed.Models,
			DefaultAgentModelID: parsed.DefaultAgentModelID,
			AgentModelSorts:     parsed.AgentModelSorts,
		}
		if parsed.Response != nil && len(parsed.Response.Models) > 0 {
			payload = *parsed.Response
		}
		if len(payload.Models) > 0 {
			var curatedIDs []string
			if len(payload.AgentModelSorts) > 0 {
				for _, g := range payload.AgentModelSorts[0].Groups {
					curatedIDs = append(curatedIDs, g.ModelIDs...)
				}
			}
			return payload.Models, curatedIDs, strings.TrimSpace(payload.DefaultAgentModelID), nil
		}
	}

	// 2. Fallback: GetUserStatus -> userStatus.cascadeModelConfigData.clientModelConfigs.
	var us struct {
		UserStatus struct {
			CascadeModelConfigData struct {
				ClientModelConfigs []struct {
					Label        string `json:"label"`
					ModelID      string `json:"modelId"`
					ModelOrAlias *struct {
						Model string `json:"model"`
						Alias string `json:"alias"`
					} `json:"modelOrAlias"`
					SupportsImages bool               `json:"supportsImages"`
					IsRecommended  bool               `json:"isRecommended"`
					Disabled       bool               `json:"disabled"`
					QuotaInfo      *upstreamQuotaInfo `json:"quotaInfo"`
				} `json:"clientModelConfigs"`
				DefaultOverrideModelConfig *struct {
					ModelOrAlias *struct {
						Model string `json:"model"`
						Alias string `json:"alias"`
					} `json:"modelOrAlias"`
				} `json:"defaultOverrideModelConfig"`
			} `json:"cascadeModelConfigData"`
		} `json:"userStatus"`
	}
	if err := client.CallUnary(ctx, "GetUserStatus", nil, &us); err == nil {
		configs := us.UserStatus.CascadeModelConfigData.ClientModelConfigs
		if len(configs) > 0 {
			rawModels := make(map[string]upstreamModel, len(configs))
			curatedIDs := make([]string, 0, len(configs))
			for _, cfg := range configs {
				if cfg.Disabled {
					continue
				}
				enum := ""
				alias := ""
				if cfg.ModelOrAlias != nil {
					enum = strings.TrimSpace(cfg.ModelOrAlias.Model)
					alias = strings.TrimSpace(cfg.ModelOrAlias.Alias)
				}
				id := firstNonEmpty(cfg.ModelID, alias, enum)
				if id == "" {
					continue
				}
				label := firstNonEmpty(cfg.Label, id)
				rawModels[id] = upstreamModel{
					DisplayName:    label,
					Model:          enum,
					Recommended:    true,
					SupportsImages: cfg.SupportsImages,
					QuotaInfo:      cfg.QuotaInfo,
				}
				curatedIDs = append(curatedIDs, id)
			}
			defaultID := ""
			if d := us.UserStatus.CascadeModelConfigData.DefaultOverrideModelConfig; d != nil && d.ModelOrAlias != nil {
				wantEnum := strings.TrimSpace(d.ModelOrAlias.Model)
				wantAlias := strings.TrimSpace(d.ModelOrAlias.Alias)
				for id, m := range rawModels {
					if (wantAlias != "" && strings.EqualFold(id, wantAlias)) || (wantEnum != "" && m.Model == wantEnum) {
						defaultID = id
						break
					}
				}
			}
			if len(rawModels) > 0 {
				return rawModels, curatedIDs, defaultID, nil
			}
		}
	}
	return nil, nil, "", primaryErr
}

func (c *modelCatalog) populate(rawModels map[string]upstreamModel, curatedIDs []string, rawDefaultID string) int {
	byID := make(map[string]modelEntry, len(rawModels))
	byName := make(map[string]modelEntry, len(rawModels))
	byEnum := make(map[string]modelEntry, len(rawModels))
	rawByLowerID := make(map[string]upstreamModel, len(rawModels))
	canonicalIDByLower := make(map[string]string, len(rawModels))
	familyEffort := make(map[string]map[string]modelEntry)

	for id, m := range rawModels {
		idTrim := strings.TrimSpace(id)
		if idTrim == "" {
			continue
		}
		name := strings.TrimSpace(m.DisplayName)
		if name == "" {
			name = idTrim
		}
		entry := modelEntry{
			ID:        idTrim,
			Name:      name,
			Enum:      strings.TrimSpace(m.Model),
			Provider:  classifyModelProvider(m.ModelProvider, idTrim, name),
			MaxTokens: int64(m.MaxTokens),
			Thinking:  m.Thinking,
			QuotaInfo: m.QuotaInfo,
		}
		lowerID := strings.ToLower(idTrim)
		byID[lowerID] = entry
		rawByLowerID[lowerID] = m
		canonicalIDByLower[lowerID] = idTrim
		lowerName := strings.ToLower(name)
		if _, exists := byName[lowerName]; !exists || !m.IsInternal {
			byName[lowerName] = entry
		}
		if entry.Enum != "" {
			if _, exists := byEnum[entry.Enum]; !exists || !m.IsInternal {
				byEnum[entry.Enum] = entry
			}
		}
	}

	curated := make([]modelEntry, 0, len(curatedIDs))
	seenName := make(map[string]struct{})
	seenID := make(map[string]struct{})
	addIfSelectable := func(id string) {
		lowerID := strings.ToLower(strings.TrimSpace(id))
		m, ok := rawByLowerID[lowerID]
		if !ok {
			// Also allow curatedIDs that specify protobuf enum strings.
			if enumEntry, enumOK := byEnum[strings.TrimSpace(id)]; enumOK {
				lowerID = strings.ToLower(enumEntry.ID)
				m, ok = rawByLowerID[lowerID]
			}
		}
		if !ok {
			return
		}
		canonID := canonicalIDByLower[lowerID]
		if !isSelectableModel(canonID, m) {
			return
		}
		if _, dup := seenID[lowerID]; dup {
			return
		}
		entry, ok := byID[lowerID]
		if !ok {
			return
		}
		nameKey := strings.ToLower(strings.TrimSpace(entry.Name))
		if _, dup := seenName[nameKey]; dup {
			return
		}
		seenID[lowerID] = struct{}{}
		seenName[nameKey] = struct{}{}
		curated = append(curated, entry)
	}

	if len(curatedIDs) > 0 {
		for _, id := range curatedIDs {
			addIfSelectable(id)
		}
	}
	if len(curated) == 0 {
		// Fallback heuristic when agentModelSorts is absent: prefer recommended models first.
		ids := make([]string, 0, len(rawModels))
		for id, m := range rawModels {
			if m.Recommended && isSelectableModel(id, m) {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			// Final fallback: accept any selectable non-internal, non-disabled model.
			for id, m := range rawModels {
				if isSelectableModel(id, m) {
					ids = append(ids, id)
				}
			}
		}
		sort.Strings(ids)
		for _, id := range ids {
			addIfSelectable(id)
		}
	}

	for _, entry := range curated {
		if fam, eff, ok := splitModelFamilyEffort(entry.ID); ok {
			if familyEffort[fam] == nil {
				familyEffort[fam] = make(map[string]modelEntry)
			}
			familyEffort[fam][eff] = entry
		}
	}

	// Register family base IDs (e.g. "gemini-4-neon") in byID so sessions configured
	// with ACP-style base model ID + separate effort resolve seamlessly.
	for fam, variants := range familyEffort {
		if _, exists := byID[fam]; exists {
			continue
		}
		if preferred, ok := pickDefaultFamilyVariant(variants, rawDefaultID); ok {
			byID[fam] = preferred
		}
	}

	defaultID := strings.TrimSpace(rawDefaultID)
	if defaultID != "" {
		if _, ok := byID[strings.ToLower(defaultID)]; !ok {
			defaultID = ""
		}
	}
	if defaultID == "" && len(curated) > 0 {
		defaultID = curated[0].ID
	}

	c.mu.Lock()
	c.fetchedAt = time.Now()
	c.curated = curated
	c.defaultID = defaultID
	c.byID = byID
	c.byName = byName
	c.byEnum = byEnum
	c.familyEffort = familyEffort
	c.mu.Unlock()
	return len(curated)
}

func pickDefaultFamilyVariant(variants map[string]modelEntry, defaultID string) (modelEntry, bool) {
	if len(variants) == 0 {
		return modelEntry{}, false
	}
	if defaultID != "" {
		for _, v := range variants {
			if strings.EqualFold(v.ID, defaultID) {
				return v, true
			}
		}
	}
	for _, pref := range []string{"high", "medium", "xhigh", "low", "max", "ultra"} {
		if v, ok := variants[pref]; ok {
			return v, true
		}
	}
	for _, v := range variants {
		return v, true
	}
	return modelEntry{}, false
}

func isSelectableModel(id string, m upstreamModel) bool {
	if m.IsInternal || m.Disabled {
		return false
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(id)), "chat_") {
		return false
	}
	if strings.HasPrefix(strings.TrimSpace(m.Model), "MODEL_GOOGLE_GEMINI_2_5_") {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(m.TagTitle), "Unavailable") {
		return false
	}
	return strings.TrimSpace(m.DisplayName) != ""
}

func classifyModelProvider(modelProvider, id, displayName string) string {
	lower := strings.ToLower(modelProvider + " " + id + " " + displayName)
	switch {
	case strings.Contains(lower, "orch") || strings.Contains(lower, "coordinator"):
		return "orchestrator"
	case strings.Contains(lower, "anthropic") || strings.Contains(lower, "claude"):
		return "claude"
	case strings.Contains(lower, "google") || strings.Contains(lower, "gemini"):
		return "gemini"
	default:
		return "other"
	}
}

func (c *modelCatalog) toModelList(currentModel string) types.ModelList {
	c.mu.RLock()
	defer c.mu.RUnlock()

	models := make([]types.ModelInfo, 0, len(c.curated))
	emittedFamily := make(map[string]bool)
	for _, entry := range c.curated {
		if fam, _, ok := splitModelFamilyEffort(entry.ID); ok {
			if variants := c.familyEffort[fam]; len(variants) > 1 {
				if emittedFamily[fam] {
					continue
				}
				emittedFamily[fam] = true
				efforts := make([]string, 0, len(variants))
				for eff := range variants {
					efforts = append(efforts, eff)
				}
				sort.Slice(efforts, func(i, j int) bool {
					return effortOrder(efforts[i]) < effortOrder(efforts[j])
				})
				models = append(models, types.ModelInfo{
					ID:            fam,
					Name:          stripTrailingParenEffort(entry.Name),
					Description:   entry.Description,
					SupportEffort: true,
					Efforts:       efforts,
				})
				continue
			}
		}
		models = append(models, types.ModelInfo{
			ID:          entry.ID,
			Name:        entry.Name,
			Description: entry.Description,
		})
	}

	cur := strings.TrimSpace(currentModel)
	if cur == "" {
		cur = c.defaultID
	}
	if fam, _, ok := splitModelFamilyEffort(cur); ok && emittedFamily[fam] {
		cur = fam
	}
	return types.ModelList{
		CurrentModelID: cur,
		Models:         models,
	}
}

// resolve maps a requested model ID (family base ID, effort-suffixed ID, or protobuf enum)
// plus optional effort override to a concrete modelEntry.
func (c *modelCatalog) resolve(modelID, effort string) (modelEntry, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	trimmed := strings.TrimSpace(modelID)
	normEffort := normalizeEffortName(effort)

	var base modelEntry
	var found bool
	if trimmed == "" || strings.EqualFold(trimmed, "default") {
		if c.defaultID != "" {
			base, found = c.byID[strings.ToLower(c.defaultID)]
		}
		if !found && len(c.curated) > 0 {
			base, found = c.curated[0], true
		}
	} else {
		lower := strings.ToLower(trimmed)
		if variants := c.familyEffort[lower]; len(variants) > 0 {
			if normEffort != "" {
				if sibling, ok := variants[normEffort]; ok {
					return sibling, true
				}
			}
			if preferred, ok := pickDefaultFamilyVariant(variants, c.defaultID); ok {
				return preferred, true
			}
		}
		if entry, ok := c.byID[lower]; ok {
			base, found = entry, true
		} else if entry, ok := c.byEnum[trimmed]; ok {
			base, found = entry, true
		} else if entry, ok := c.byName[lower]; ok {
			base, found = entry, true
		}
	}
	if !found {
		return modelEntry{}, false
	}

	if normEffort != "" {
		if fam, _, ok := splitModelFamilyEffort(base.ID); ok {
			if variants := c.familyEffort[fam]; variants != nil {
				if sibling, ok := variants[normEffort]; ok {
					return sibling, true
				}
			}
		}
	}
	return base, true
}

func (c *modelCatalog) lookupEnum(enum string) (modelEntry, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entry, ok := c.byEnum[strings.TrimSpace(enum)]
	return entry, ok
}

func (c *modelCatalog) defaultModelID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.defaultID
}

// buildCascadeConfig constructs the cascadeConfig map expected by SendUserCascadeMessage
// and GetSlashCommands.
func buildCascadeConfig(entry modelEntry, base json.RawMessage) map[string]any {
	cfg := make(map[string]any)
	if len(base) > 0 {
		_ = json.Unmarshal(base, &cfg)
	}
	// Strip stale permission overrides so server-level settings apply cleanly.
	delete(cfg, "permissionConfig")

	plannerCfg, _ := cfg["plannerConfig"].(map[string]any)
	if plannerCfg == nil {
		plannerCfg = make(map[string]any)
	}
	if entry.Enum != "" {
		plannerCfg["planModel"] = entry.Enum
		plannerCfg["requestedModel"] = map[string]any{
			"model": entry.Enum,
		}
	}
	if entry.ID != "" {
		plannerCfg["modelName"] = entry.ID
	}
	delete(plannerCfg, "planExecuteConfig")
	delete(plannerCfg, "declarativeMixinConfig")
	cfg["plannerConfig"] = plannerCfg

	checkpointCfg, _ := cfg["checkpointConfig"].(map[string]any)
	if checkpointCfg == nil {
		checkpointCfg = make(map[string]any)
	}
	// Never hardcode or carry stale per-model token limits across turns or
	// model switches; let the language server apply its own default for the
	// active model.
	delete(checkpointCfg, "maxTokenLimit")
	delete(checkpointCfg, "tokenThreshold")
	if entry.Provider == "claude" {
		checkpointCfg["isSync"] = false
		checkpointCfg["useLastPlannerModel"] = false
	} else {
		checkpointCfg["isSync"] = true
		checkpointCfg["useLastPlannerModel"] = true
	}
	cfg["checkpointConfig"] = checkpointCfg
	return cfg
}

type upstreamSlashCommand struct {
	Info        json.RawMessage `json:"info"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
}

type slashCommandCatalog struct {
	mu         sync.RWMutex
	fetchedAt  time.Time
	commands   []types.CommandInfo
	infoByName map[string]json.RawMessage // lowercased name -> raw SlashCommandInfo JSON
}

func newSlashCommandCatalog() *slashCommandCatalog {
	return &slashCommandCatalog{
		infoByName: make(map[string]json.RawMessage),
	}
}

func (sc *slashCommandCatalog) ensureFresh(ctx context.Context, client *Client, models *modelCatalog) error {
	if sc == nil || client == nil {
		return errors.New("slash command catalog not initialized")
	}
	sc.mu.RLock()
	fresh := sc.fetchedAt != (time.Time{}) && time.Since(sc.fetchedAt) < commandCatalogTTL
	sc.mu.RUnlock()
	if fresh {
		return nil
	}
	return sc.refresh(ctx, client, models)
}

func (sc *slashCommandCatalog) refresh(ctx context.Context, client *Client, models *modelCatalog) error {
	if models != nil {
		_ = models.ensureFresh(ctx, client)
	}
	var entry modelEntry
	if models != nil {
		entry, _ = models.resolve("", "")
	}
	if entry.Enum == "" {
		entry = modelEntry{ID: "gemini-3.8-flash-high", Enum: "MODEL_PLACEHOLDER_M318", Provider: "gemini"}
	}
	cfg := buildCascadeConfig(entry, nil)

	var resp struct {
		Commands []upstreamSlashCommand `json:"commands"`
	}
	if err := client.CallUnary(ctx, "GetSlashCommands", map[string]any{"cascadeConfig": cfg}, &resp); err != nil {
		return err
	}

	infoByName := make(map[string]json.RawMessage, len(resp.Commands))
	commands := make([]types.CommandInfo, 0, len(resp.Commands))
	for _, cmd := range resp.Commands {
		var info struct {
			Name string `json:"name"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(cmd.Info, &info); err != nil || strings.TrimSpace(info.Name) == "" {
			continue
		}
		name := strings.TrimSpace(info.Name)
		key := strings.ToLower(name)
		if _, dup := infoByName[key]; dup {
			continue
		}
		infoByName[key] = cmd.Info
		desc := strings.TrimSpace(cmd.Description)
		if desc == "" {
			desc = strings.TrimSpace(cmd.Title)
		}
		commands = append(commands, types.CommandInfo{
			Name:        name,
			Description: desc,
		})
	}
	sort.Slice(commands, func(i, j int) bool {
		return commands[i].Name < commands[j].Name
	})

	sc.mu.Lock()
	sc.fetchedAt = time.Now()
	sc.commands = commands
	sc.infoByName = infoByName
	sc.mu.Unlock()
	return nil
}

func (sc *slashCommandCatalog) list() types.CommandList {
	sc.mu.RLock()
	defer sc.mu.RUnlock()
	out := make([]types.CommandInfo, len(sc.commands))
	copy(out, sc.commands)
	return types.CommandList{Commands: out}
}

// buildMessageItems expands a leading "/command ..." into a native Antigravity
// ContextScopeItem slashCommand entry plus text item when the command exists in catalog.
func (sc *slashCommandCatalog) buildMessageItems(content string) []map[string]any {
	trimmed := strings.TrimSpace(content)
	if sc != nil && strings.HasPrefix(trimmed, "/") && len(trimmed) > 1 {
		rest := trimmed[1:]
		cmdName := rest
		remainder := ""
		if idx := strings.IndexAny(rest, " \t\r\n"); idx >= 0 {
			cmdName = rest[:idx]
			remainder = strings.TrimSpace(rest[idx+1:])
		}
		sc.mu.RLock()
		rawInfo, ok := sc.infoByName[strings.ToLower(strings.TrimSpace(cmdName))]
		sc.mu.RUnlock()
		if ok && len(rawInfo) > 0 {
			var infoObj any
			if json.Unmarshal(rawInfo, &infoObj) == nil {
				items := []map[string]any{
					{
						"item": map[string]any{
							"slashCommand": map[string]any{
								"info": infoObj,
							},
						},
					},
				}
				if remainder != "" {
					items = append(items, map[string]any{"text": " " + remainder})
				}
				return items
			}
		}
	}
	return []map[string]any{
		{"text": content},
	}
}

// QuotaBucket mirrors agent.AntigravityQuotaBucket without creating a package cycle.
type QuotaBucket struct {
	ID                string
	Name              string
	Description       string
	Window            string
	RemainingFraction float64
	RemainingPercent  int
	ResetTime         string
	ResetsAt          int64
}

type QuotaGroup struct {
	Name        string
	Description string
	Buckets     []QuotaBucket
}

type QuotaStatus struct {
	Available   bool
	Description string
	Groups      []QuotaGroup
	FetchedAt   int64
}

// FetchQuota retrieves live quota buckets via RetrieveUserQuotaSummary (falling back to
// GetAvailableModels quotaInfo if summary RPC is unavailable).
func (r *Runtime) FetchQuota(ctx context.Context, opts OpenOptions) (QuotaStatus, error) {
	inst, err := r.EnsureInstance(ctx, opts)
	if err != nil {
		return QuotaStatus{}, err
	}
	return fetchQuotaFromClient(ctx, inst.client, inst.models, time.Now())
}

func fetchQuotaFromClient(ctx context.Context, client *Client, models *modelCatalog, now time.Time) (QuotaStatus, error) {
	if client == nil {
		return QuotaStatus{}, errors.New("antigravity client not initialized")
	}

	type rawQuotaBucket struct {
		BucketID               string   `json:"bucketId"`
		BucketIDSnake          string   `json:"bucket_id"`
		ID                     string   `json:"id"`
		DisplayName            string   `json:"displayName"`
		Name                   string   `json:"name"`
		Description            string   `json:"description"`
		Window                 string   `json:"window"`
		RemainingFraction      *float64 `json:"remainingFraction"`
		RemainingFractionSnake *float64 `json:"remaining_fraction"`
		ResetTime              string   `json:"resetTime"`
		ResetTimeSnake         string   `json:"reset_time"`
	}
	type rawQuotaGroup struct {
		DisplayName      string           `json:"displayName"`
		DisplayNameSnake string           `json:"display_name"`
		Name             string           `json:"name"`
		Description      string           `json:"description"`
		Buckets          []rawQuotaBucket `json:"buckets"`
	}
	type rawQuotaPayload struct {
		Description string           `json:"description"`
		Groups      []rawQuotaGroup  `json:"groups"`
		Buckets     []rawQuotaBucket `json:"buckets"`
	}
	var parsed struct {
		Description string           `json:"description"`
		Groups      []rawQuotaGroup  `json:"groups"`
		Buckets     []rawQuotaBucket `json:"buckets"`
		Response    *rawQuotaPayload `json:"response"`
	}

	buildBucket := func(b rawQuotaBucket) (QuotaBucket, bool) {
		fracPtr := b.RemainingFraction
		if fracPtr == nil {
			fracPtr = b.RemainingFractionSnake
		}
		if fracPtr == nil {
			return QuotaBucket{}, false
		}
		frac := clampFraction(*fracPtr)
		bid := firstNonEmpty(b.BucketID, b.BucketIDSnake, b.ID)
		window := inferQuotaWindow(firstNonEmpty(b.Window, bid, b.DisplayName, b.Name))
		bName := firstNonEmpty(b.DisplayName, b.Name, defaultQuotaBucketName(window, bid))
		resetTime := firstNonEmpty(b.ResetTime, b.ResetTimeSnake)
		return QuotaBucket{
			ID:                bid,
			Name:              bName,
			Description:       strings.TrimSpace(b.Description),
			Window:            window,
			RemainingFraction: frac,
			RemainingPercent:  int(math.Round(frac * 100)),
			ResetTime:         resetTime,
			ResetsAt:          parseRFC3339Unix(resetTime),
		}, true
	}

	if err := client.CallUnary(ctx, "RetrieveUserQuotaSummary", nil, &parsed); err == nil {
		payload := rawQuotaPayload{
			Description: parsed.Description,
			Groups:      parsed.Groups,
			Buckets:     parsed.Buckets,
		}
		if parsed.Response != nil && (len(parsed.Response.Groups) > 0 || len(parsed.Response.Buckets) > 0) {
			payload = *parsed.Response
		}
		out := QuotaStatus{
			Description: strings.TrimSpace(payload.Description),
			FetchedAt:   now.Unix(),
		}
		for _, g := range payload.Groups {
			groupName := firstNonEmpty(g.DisplayName, g.DisplayNameSnake, g.Name)
			buckets := make([]QuotaBucket, 0, len(g.Buckets))
			for _, b := range g.Buckets {
				if nb, ok := buildBucket(b); ok {
					buckets = append(buckets, nb)
				}
			}
			if len(buckets) == 0 {
				continue
			}
			out.Groups = append(out.Groups, QuotaGroup{
				Name:        groupName,
				Description: strings.TrimSpace(g.Description),
				Buckets:     buckets,
			})
		}
		if len(out.Groups) == 0 && len(payload.Buckets) > 0 {
			groupOrder := []string{}
			byGroup := make(map[string][]QuotaBucket)
			for _, b := range payload.Buckets {
				nb, ok := buildBucket(b)
				if !ok {
					continue
				}
				gName := inferQuotaGroupName(nb.ID, nb.Name)
				if _, exists := byGroup[gName]; !exists {
					groupOrder = append(groupOrder, gName)
				}
				byGroup[gName] = append(byGroup[gName], nb)
			}
			for _, gName := range groupOrder {
				out.Groups = append(out.Groups, QuotaGroup{
					Name:    gName,
					Buckets: byGroup[gName],
				})
			}
		}
		if len(out.Groups) > 0 {
			out.Available = true
			return out, nil
		}
	}

	// Fallback: derive pool fractions from GetAvailableModels quotaInfo.
	if models == nil {
		models = newModelCatalog()
	}
	if err := models.refresh(ctx, client); err != nil {
		return QuotaStatus{}, fmt.Errorf("fetch antigravity quota: %w", err)
	}
	models.mu.RLock()
	defer models.mu.RUnlock()

	type poolSample struct {
		name      string
		fraction  float64
		resetTime string
	}
	pools := make(map[string]poolSample)
	for _, entry := range models.curated {
		if entry.QuotaInfo == nil || entry.QuotaInfo.RemainingFraction == nil {
			continue
		}
		poolKey := entry.Provider
		if poolKey != "gemini" && poolKey != "claude" {
			continue
		}
		if _, exists := pools[poolKey]; exists {
			continue
		}
		display := "Gemini Models"
		if poolKey == "claude" {
			display = "Claude and GPT models"
		}
		pools[poolKey] = poolSample{
			name:      display,
			fraction:  clampFraction(*entry.QuotaInfo.RemainingFraction),
			resetTime: strings.TrimSpace(entry.QuotaInfo.ResetTime),
		}
	}

	out := QuotaStatus{FetchedAt: now.Unix()}
	for _, key := range []string{"gemini", "claude"} {
		sample, ok := pools[key]
		if !ok {
			continue
		}
		out.Groups = append(out.Groups, QuotaGroup{
			Name: sample.name,
			Buckets: []QuotaBucket{
				{
					ID:                key + "-quota",
					Name:              "Quota Remaining",
					RemainingFraction: sample.fraction,
					RemainingPercent:  int(math.Round(sample.fraction * 100)),
					ResetTime:         sample.resetTime,
					ResetsAt:          parseRFC3339Unix(sample.resetTime),
				},
			},
		})
	}
	if len(out.Groups) > 0 {
		out.Available = true
	}
	return out, nil
}

func clampFraction(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func inferQuotaWindow(s string) string {
	lower := strings.ToLower(strings.TrimSpace(s))
	switch {
	case strings.Contains(lower, "5h") || strings.Contains(lower, "five_hour") || strings.Contains(lower, "five hour") || strings.Contains(lower, "5-hour"):
		return "5h"
	case strings.Contains(lower, "week"):
		return "weekly"
	default:
		return ""
	}
}

func defaultQuotaBucketName(window, id string) string {
	switch window {
	case "5h":
		return "Five Hour Limit Remaining"
	case "weekly":
		return "Weekly Limit Remaining"
	default:
		if strings.TrimSpace(id) != "" {
			return id
		}
		return "Quota Remaining"
	}
}

func inferQuotaGroupName(bucketID, bucketName string) string {
	lower := strings.ToLower(strings.TrimSpace(bucketID + " " + bucketName))
	switch {
	case strings.Contains(lower, "gemini"):
		return "Gemini Models"
	case strings.Contains(lower, "3p") || strings.Contains(lower, "claude") || strings.Contains(lower, "gpt"):
		return "Claude and GPT models"
	default:
		return "Quota"
	}
}

func parseRFC3339Unix(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.Unix()
		}
	}
	return 0
}
