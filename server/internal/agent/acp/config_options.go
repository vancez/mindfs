package acp

import (
	"context"
	"log"
	"strings"
	"time"

	types "mindfs/server/internal/agent/types"

	acpsdk "github.com/coder/acp-go-sdk"
)

const (
	maxThoughtLevelProbeModels      = 32
	thoughtLevelDiscoverySampleSize = 2
	thoughtLevelProbeTimeout        = 5 * time.Second
)

func cloneConfigOptions(options []acpsdk.SessionConfigOption) []acpsdk.SessionConfigOption {
	if len(options) == 0 {
		return nil
	}
	return append([]acpsdk.SessionConfigOption(nil), options...)
}

func findSelectConfigOption(options []acpsdk.SessionConfigOption, category acpsdk.SessionConfigOptionCategory) (acpsdk.SessionConfigOptionSelect, bool) {
	for _, option := range options {
		if option.Select == nil || option.Select.Category == nil {
			continue
		}
		if *option.Select.Category == category {
			return *option.Select, true
		}
	}
	return acpsdk.SessionConfigOptionSelect{}, false
}

func hasSelectConfigOption(options []acpsdk.SessionConfigOption, category acpsdk.SessionConfigOptionCategory) bool {
	_, ok := findSelectConfigOption(options, category)
	return ok
}

func configOptionCurrentValue(options []acpsdk.SessionConfigOption, category acpsdk.SessionConfigOptionCategory) string {
	option, ok := findSelectConfigOption(options, category)
	if !ok {
		return ""
	}
	return strings.TrimSpace(string(option.CurrentValue))
}

func thoughtLevelOptionValues(options []acpsdk.SessionConfigOption) []string {
	option, ok := findSelectConfigOption(options, acpsdk.SessionConfigOptionCategoryThoughtLevel)
	if !ok {
		return nil
	}
	values := make([]string, 0)
	seen := make(map[string]struct{})
	for _, item := range flattenSelectOptions(option.Options) {
		id := strings.TrimSpace(string(item.Value))
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		values = append(values, id)
	}
	if len(values) == 0 {
		return nil
	}
	return values
}

func mapModelConfigOptions(options []acpsdk.SessionConfigOption) types.ModelList {
	option, ok := findSelectConfigOption(options, acpsdk.SessionConfigOptionCategoryModel)
	if !ok {
		return types.ModelList{}
	}
	models := make([]types.ModelInfo, 0)
	supportEffort := hasSelectConfigOption(options, acpsdk.SessionConfigOptionCategoryThoughtLevel)
	efforts := thoughtLevelOptionValues(options)
	for _, value := range flattenSelectOptions(option.Options) {
		id := strings.TrimSpace(string(value.Value))
		if id == "" {
			continue
		}
		models = append(models, types.ModelInfo{
			ID:            id,
			Name:          firstNonEmpty(strings.TrimSpace(value.Name), id),
			Description:   stringPtrValue(value.Description),
			SupportEffort: supportEffort,
			Efforts:       append([]string(nil), efforts...),
		})
	}
	return types.ModelList{
		CurrentModelID: strings.TrimSpace(string(option.CurrentValue)),
		Models:         models,
	}
}

func probeModelThoughtLevels(
	ctx context.Context,
	initialOptions []acpsdk.SessionConfigOption,
	models types.ModelList,
	selectModel func(context.Context, string) ([]acpsdk.SessionConfigOption, error),
) (types.ModelList, []acpsdk.SessionConfigOption) {
	if selectModel == nil || len(models.Models) <= 1 || !hasSelectConfigOption(initialOptions, acpsdk.SessionConfigOptionCategoryModel) {
		return models, initialOptions
	}

	initialModel := strings.TrimSpace(models.CurrentModelID)
	sawThoughtLevel := hasSelectConfigOption(initialOptions, acpsdk.SessionConfigOptionCategoryThoughtLevel)
	probeCtx, cancel := context.WithTimeout(ctx, thoughtLevelProbeTimeout)
	defer cancel()

	switched := false
	sampledWithoutThoughtLevel := 0
	probedCount := 0
	for i := range models.Models {
		modelID := strings.TrimSpace(models.Models[i].ID)
		if modelID == "" || modelID == initialModel {
			continue
		}
		if probedCount >= maxThoughtLevelProbeModels {
			break
		}
		if !sawThoughtLevel && sampledWithoutThoughtLevel >= thoughtLevelDiscoverySampleSize {
			break
		}
		if probeCtx.Err() != nil {
			break
		}
		probedCount++
		nextOptions, err := selectModel(probeCtx, modelID)
		if err != nil {
			log.Printf("[agent/acp] probe.model_thought_level.error model=%s err=%v", modelID, err)
			if probeCtx.Err() != nil {
				break
			}
			continue
		}
		switched = true
		supportEffort := hasSelectConfigOption(nextOptions, acpsdk.SessionConfigOptionCategoryThoughtLevel)
		efforts := thoughtLevelOptionValues(nextOptions)
		models.Models[i].SupportEffort = supportEffort
		models.Models[i].Efforts = efforts
		if supportEffort {
			sawThoughtLevel = true
		} else if !sawThoughtLevel {
			sampledWithoutThoughtLevel++
		}
	}

	restoredOptions := initialOptions
	if switched && initialModel != "" && ctx.Err() == nil {
		restoreCtx, restoreCancel := context.WithTimeout(ctx, thoughtLevelProbeTimeout)
		defer restoreCancel()
		if opts, err := selectModel(restoreCtx, initialModel); err != nil {
			log.Printf("[agent/acp] probe.model_thought_level.restore_error model=%s err=%v", initialModel, err)
		} else {
			restoredOptions = opts
		}
	}
	return models, restoredOptions
}

func mapModeConfigOptions(options []acpsdk.SessionConfigOption) types.ModeList {
	option, ok := findSelectConfigOption(options, acpsdk.SessionConfigOptionCategoryMode)
	if !ok {
		return types.ModeList{}
	}
	modes := make([]types.ModeInfo, 0)
	for _, value := range flattenSelectOptions(option.Options) {
		id := strings.TrimSpace(string(value.Value))
		if id == "" {
			continue
		}
		modes = append(modes, types.ModeInfo{
			ID:          id,
			Name:        firstNonEmpty(strings.TrimSpace(value.Name), id),
			Description: stringPtrValue(value.Description),
		})
	}
	return types.ModeList{
		CurrentModeID: strings.TrimSpace(string(option.CurrentValue)),
		Modes:         modes,
	}
}

func flattenSelectOptions(options acpsdk.SessionConfigSelectOptions) []acpsdk.SessionConfigSelectOption {
	if options.Ungrouped != nil {
		return append([]acpsdk.SessionConfigSelectOption(nil), (*options.Ungrouped)...)
	}
	if options.Grouped == nil {
		return nil
	}
	out := make([]acpsdk.SessionConfigSelectOption, 0)
	for _, group := range *options.Grouped {
		out = append(out, group.Options...)
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func stringPtrValue(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}
