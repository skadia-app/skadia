package agent

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"strconv"
	"strings"
)

var ErrChatProfileDisabled = errors.New("chat profile is disabled")

// ModelProfile is the resolved chat profile. Under the auto and custom base
// profiles its fields come from two presets: the budget axis (what fits into
// the configured context window) and the capability axis (how strong the
// model is); mixProfileAxes defines which field belongs to which axis.
type ModelProfile struct {
	Enabled  bool `json:"enabled"`
	MaxTools int  `json:"max_tools"`
	// UseRouter is the legacy planner switch. It stays until the planner
	// reads ToolExposure; presets keep their historic values.
	UseRouter bool `json:"use_router"`
	// ToolExposure selects how tools are offered: auto, full, index or
	// domains. Every preset uses auto.
	ToolExposure      string  `json:"tool_exposure"`
	MaxToolsPerTurn   int     `json:"max_tools_per_turn"`
	ToolResultLimit   int     `json:"tool_result_limit"`
	EnableSQLAgent    bool    `json:"enable_sql_agent"`
	FewShotCount      int     `json:"few_shot_count"`
	SystemPromptMode  string  `json:"system_prompt_mode"`
	MaxContextTokens  int     `json:"max_context_tokens"`
	HistoryMessages   int     `json:"history_messages"`
	Temperature       float64 `json:"temperature"`
	TopP              float64 `json:"top_p"`
	PresencePenalty   float64 `json:"presence_penalty"`
	MaxResponseTokens int     `json:"max_response_tokens"`
	// MaxHops is the number of model rounds per turn.
	MaxHops int `json:"max_hops"`
	// ReplayTurns is how many earlier assistant turns replay their tool
	// results. It follows the budget axis and is not user-overridable.
	ReplayTurns             int  `json:"replay_turns"`
	HasContextTokenOverride bool `json:"-"`
}

// Tool exposure modes. Auto picks the mode from the context budget; the
// others force a mode.
const (
	ToolExposureAuto    = "auto"
	ToolExposureFull    = "full"
	ToolExposureIndex   = "index"
	ToolExposureDomains = "domains"
)

// IsValidToolExposure reports whether mode is a known tool exposure mode.
func IsValidToolExposure(mode string) bool {
	switch mode {
	case ToolExposureAuto, ToolExposureFull, ToolExposureIndex, ToolExposureDomains:
		return true
	}
	return false
}

// Bounds for a user override of max_hops.
const (
	MaxHopsOverrideMin = 2
	MaxHopsOverrideMax = 16
)

var defaultProfiles = map[string]ModelProfile{
	"tiny": {
		Enabled: true, MaxTools: 4, UseRouter: true, ToolExposure: ToolExposureAuto, MaxToolsPerTurn: 1, ToolResultLimit: 5,
		EnableSQLAgent: false, FewShotCount: 3, SystemPromptMode: "compact",
		MaxContextTokens: 4096, HistoryMessages: 5,
		Temperature: 0.2, TopP: 0.8, PresencePenalty: 0.3, MaxResponseTokens: 1000,
		MaxHops: 5, ReplayTurns: 0,
	},
	"small": {
		Enabled: true, MaxTools: 6, UseRouter: true, ToolExposure: ToolExposureAuto, MaxToolsPerTurn: 3, ToolResultLimit: 12,
		EnableSQLAgent: true, FewShotCount: 3, SystemPromptMode: "compact",
		MaxContextTokens: 12000, HistoryMessages: 10,
		Temperature: 0.3, TopP: 0.9, PresencePenalty: 0.3, MaxResponseTokens: 3000,
		MaxHops: 6, ReplayTurns: 1,
	},
	"medium": {
		Enabled: true, MaxTools: 10, UseRouter: true, ToolExposure: ToolExposureAuto, MaxToolsPerTurn: 4, ToolResultLimit: 15,
		EnableSQLAgent: true, FewShotCount: 2, SystemPromptMode: "standard",
		MaxContextTokens: 32000, HistoryMessages: 20,
		Temperature: 0.5, TopP: 0.9, PresencePenalty: 0.4, MaxResponseTokens: 6000,
		MaxHops: 8, ReplayTurns: 2,
	},
	"large": {
		Enabled: true, MaxTools: 20, UseRouter: false, ToolExposure: ToolExposureAuto, MaxToolsPerTurn: 5, ToolResultLimit: 50,
		EnableSQLAgent: true, FewShotCount: 0, SystemPromptMode: "rich",
		MaxContextTokens: 128000, HistoryMessages: 30,
		Temperature: 0.7, TopP: 0.95, PresencePenalty: 0.5, MaxResponseTokens: 12000,
		MaxHops: 12, ReplayTurns: 4,
	},
}

// IsConcreteProfile reports whether name is one of the four presets
// (tiny, small, medium, large).
func IsConcreteProfile(name string) bool {
	_, ok := defaultProfiles[name]
	return ok
}

// Sources a profile axis can be resolved from.
const (
	ProfileSourceContextWindow = "context_window"
	ProfileSourceModelName     = "model_name"
	ProfileSourceUserOverride  = "user_override"
)

// Budget axis thresholds on the configured context window, in tokens.
const (
	budgetTinyBelowTokens   = 6000
	budgetSmallBelowTokens  = 16000
	budgetMediumBelowTokens = 64000
)

// ProfileResolution names the preset chosen for each axis and where it came
// from (context_window, model_name or user_override).
type ProfileResolution struct {
	BudgetProfile          string `json:"budget_profile"`
	BudgetResolvedFrom     string `json:"budget_resolved_from"`
	CapabilityProfile      string `json:"capability_profile"`
	CapabilityResolvedFrom string `json:"capability_resolved_from"`
}

// ProfileRequest is the input of ResolveProfile.
type ProfileRequest struct {
	// BaseProfile is auto, custom or one of the presets. Unknown names fall
	// back to the small preset on both axes.
	BaseProfile string
	// CapabilityProfile is the user's choice of model class (a preset name,
	// empty for automatic). It only applies to auto and custom.
	CapabilityProfile string
	// ModelName is the configured tool_agent model.
	ModelName string
	// ContextWindow is the configured context window of the tool_agent role
	// (role configuration or its fallback); <= 0 means none is configured.
	ContextWindow int
	// Overrides are the stored custom overrides; they apply to every base
	// profile.
	Overrides map[string]any
}

var (
	modelSizeKeywordRE    = regexp.MustCompile(`\b(mini|nano|micro|tiny)\b`)
	modelSizeMoERE        = regexp.MustCompile(`(?i)(^|[^.\d])(\d+)x(\d+(?:\.\d+)?)b($|[^\w])`)
	modelSizeParamRE      = regexp.MustCompile(`(?i)(^|[^.\d])(\d+(?:\.\d+)?)b($|[^\w])`)
	modelSizeReasoningORE = regexp.MustCompile(`(?i)(^|[/:_-])o[134]($|[-/:_.])`)
)

type ProfileStore interface {
	GetMLUserSetting(ctx context.Context, userID, key string) ([]byte, error)
}

// ProfileDefaults is the response of the chat profile defaults endpoint.
//
// AutoResolvedProfile is kept for compatibility: it is the model class
// detected from the model name (the capability axis without a user choice).
// AutoBudgetProfile is the budget axis under auto (from the context window,
// or the detected model class without one). BudgetProfile,
// CapabilityProfile and their *ResolvedFrom fields describe the effective
// resolution of the user's stored chat profile.
type ProfileDefaults struct {
	DefaultProfile         string                  `json:"default_profile"`
	AutoResolvedProfile    string                  `json:"auto_resolved_profile,omitempty"`
	AutoBudgetProfile      string                  `json:"auto_budget_profile,omitempty"`
	BudgetProfile          string                  `json:"budget_profile,omitempty"`
	BudgetResolvedFrom     string                  `json:"budget_resolved_from,omitempty"`
	CapabilityProfile      string                  `json:"capability_profile,omitempty"`
	CapabilityResolvedFrom string                  `json:"capability_resolved_from,omitempty"`
	ActiveContextWindow    *int                    `json:"active_context_window,omitempty"`
	Presets                map[string]ModelProfile `json:"presets"`
}

func ChatProfileDefaults(defaultProfile string) ProfileDefaults {
	if defaultProfile == "" {
		defaultProfile = "auto"
	}
	return ProfileDefaults{
		DefaultProfile: defaultProfile,
		Presets:        maps.Clone(defaultProfiles),
	}
}

// ResolveChatProfileDefaults returns ChatProfileDefaults with the axis
// resolution for userID's stored chat profile, the tool_agent model name and
// its configured context window (<= 0 for none).
func ResolveChatProfileDefaults(ctx context.Context, store ProfileStore, userID, defaultProfile, modelName string, contextWindow int) ProfileDefaults {
	defaults := ChatProfileDefaults(defaultProfile)
	setting, hasSetting := loadUserProfileSetting(ctx, store, userID)
	_, resolution := resolveProfileFromSetting(setting, hasSetting, defaults.DefaultProfile, modelName, contextWindow)
	auto := resolveProfileAxes("auto", "", modelName, contextWindow)

	defaults.AutoResolvedProfile = auto.CapabilityProfile
	defaults.AutoBudgetProfile = auto.BudgetProfile
	defaults.BudgetProfile = resolution.BudgetProfile
	defaults.BudgetResolvedFrom = resolution.BudgetResolvedFrom
	defaults.CapabilityProfile = resolution.CapabilityProfile
	defaults.CapabilityResolvedFrom = resolution.CapabilityResolvedFrom
	return defaults
}

func DetectModelSize(modelName string) string {
	rawName := strings.ToLower(strings.TrimSpace(modelName))

	// 1. Explicit parameter size (MoE or single size) takes precedence so
	// distilled/open-weight models like deepseek-r1-distill-qwen-7b, gpt4all-7b,
	// or command-r7b resolve by their actual parameter count.
	if match := modelSizeMoERE.FindStringSubmatch(rawName); len(match) == 5 {
		experts, errA := strconv.ParseFloat(match[2], 64)
		perExpert, errB := strconv.ParseFloat(match[3], 64)
		if errA == nil && errB == nil && experts > 0 && perExpert > 0 {
			return classifyModelParamCount(experts * perExpert)
		}
	}
	if match := modelSizeParamRE.FindStringSubmatch(rawName); len(match) == 4 {
		params, err := strconv.ParseFloat(match[2], 64)
		if err == nil && params > 0 {
			return classifyModelParamCount(params)
		}
	}

	// 2. Proprietary and hosted flagship model families (no explicit b-size).
	name := strings.ReplaceAll(strings.ReplaceAll(rawName, "-", ""), "_", "")
	for _, family := range []string{
		"claude", "gpt4", "gpt5", "gemini", "commandr", "grok",
		"mistrallarge", "deepseekchat", "deepseekreasoner", "deepseekv3", "deepseekr1", "deepr1",
	} {
		if strings.Contains(name, family) {
			return "large"
		}
	}
	if modelSizeReasoningORE.MatchString(rawName) {
		return "large"
	}

	// 3. Small-keyword heuristic for unlabeled compact local models.
	if modelSizeKeywordRE.MatchString(rawName) {
		return "tiny"
	}

	// 4. Default fallback.
	return "small"
}

func classifyModelParamCount(params float64) string {
	if params <= 4.0 {
		return "tiny"
	}
	if params <= 12.0 {
		return "small"
	}
	if params <= 40.0 {
		return "medium"
	}
	return "large"
}

// budgetProfileForWindow maps a configured context window to a preset.
func budgetProfileForWindow(contextWindow int) string {
	switch {
	case contextWindow < budgetTinyBelowTokens:
		return "tiny"
	case contextWindow < budgetSmallBelowTokens:
		return "small"
	case contextWindow < budgetMediumBelowTokens:
		return "medium"
	default:
		return "large"
	}
}

// resolveProfileAxes picks the budget and capability presets.
//
// An explicit preset applies to both axes. Under auto and custom the
// capability axis follows the user's capability choice or the model name
// (small when nothing matches), and the budget axis follows the configured
// context window, or the capability axis when no window is configured.
func resolveProfileAxes(baseProfile, capabilityProfile, modelName string, contextWindow int) ProfileResolution {
	if baseProfile != "auto" && baseProfile != "custom" {
		name := baseProfile
		if !IsConcreteProfile(name) {
			// Unknown names keep the historic small fallback.
			name = "small"
		}
		return ProfileResolution{
			BudgetProfile: name, BudgetResolvedFrom: ProfileSourceUserOverride,
			CapabilityProfile: name, CapabilityResolvedFrom: ProfileSourceUserOverride,
		}
	}

	var resolution ProfileResolution
	switch {
	case IsConcreteProfile(capabilityProfile):
		resolution.CapabilityProfile = capabilityProfile
		resolution.CapabilityResolvedFrom = ProfileSourceUserOverride
	case strings.TrimSpace(modelName) == "":
		resolution.CapabilityProfile = "small"
		resolution.CapabilityResolvedFrom = ProfileSourceModelName
	default:
		resolution.CapabilityProfile = DetectModelSize(modelName)
		resolution.CapabilityResolvedFrom = ProfileSourceModelName
	}

	if contextWindow > 0 {
		resolution.BudgetProfile = budgetProfileForWindow(contextWindow)
		resolution.BudgetResolvedFrom = ProfileSourceContextWindow
	} else {
		resolution.BudgetProfile = resolution.CapabilityProfile
		resolution.BudgetResolvedFrom = resolution.CapabilityResolvedFrom
	}
	return resolution
}

// mixProfileAxes takes the budget fields (everything that only depends on
// how much fits into a request) from budget and all other fields from
// capability (how much guidance and freedom the model gets).
func mixProfileAxes(budget, capability ModelProfile) ModelProfile {
	profile := capability
	profile.MaxTools = budget.MaxTools
	profile.HistoryMessages = budget.HistoryMessages
	profile.ToolResultLimit = budget.ToolResultLimit
	profile.MaxResponseTokens = budget.MaxResponseTokens
	profile.MaxContextTokens = budget.MaxContextTokens
	profile.ReplayTurns = budget.ReplayTurns
	profile.UseRouter = budget.UseRouter
	return profile
}

// ResolveProfile resolves a chat profile from its two axes and applies the
// overrides. The resolution is returned separately so that ModelProfile
// stays the plain preset shape that is serialized and compared.
func ResolveProfile(req ProfileRequest) (ModelProfile, ProfileResolution) {
	resolution := resolveProfileAxes(req.BaseProfile, req.CapabilityProfile, req.ModelName, req.ContextWindow)
	profile := mixProfileAxes(defaultProfiles[resolution.BudgetProfile], defaultProfiles[resolution.CapabilityProfile])
	applyProfileOverrides(&profile, req.Overrides)
	return profile, resolution
}

// GetProfile resolves a profile without a configured context window, so the
// budget axis follows the model class.
func GetProfile(profileName, modelName string, overrides map[string]any) ModelProfile {
	profile, _ := ResolveProfile(ProfileRequest{BaseProfile: profileName, ModelName: modelName, Overrides: overrides})
	return profile
}

// userProfileSetting is the stored ml_user_settings value under
// "chat_profile".
type userProfileSetting struct {
	Enabled     *bool  `json:"enabled"`
	BaseProfile string `json:"base_profile"`
	// CapabilityProfile is the user's choice of model class (a preset name,
	// empty for automatic). It only applies to auto and custom.
	CapabilityProfile string         `json:"capability_profile"`
	Overrides         map[string]any `json:"overrides"`
}

func loadUserProfileSetting(ctx context.Context, store ProfileStore, userID string) (userProfileSetting, bool) {
	if store == nil {
		return userProfileSetting{}, false
	}
	valueJSON, err := store.GetMLUserSetting(ctx, userID, "chat_profile")
	if err != nil || len(valueJSON) == 0 {
		return userProfileSetting{}, false
	}
	var setting userProfileSetting
	if err := json.Unmarshal(valueJSON, &setting); err != nil {
		return userProfileSetting{}, false
	}
	return setting, true
}

func resolveProfileFromSetting(setting userProfileSetting, hasSetting bool, defaultProfile, modelName string, contextWindow int) (ModelProfile, ProfileResolution) {
	if defaultProfile == "" {
		defaultProfile = "auto"
	}
	if !hasSetting {
		return ResolveProfile(ProfileRequest{BaseProfile: defaultProfile, ModelName: modelName, ContextWindow: contextWindow})
	}
	baseProfile := setting.BaseProfile
	if baseProfile == "" {
		baseProfile = defaultProfile
	}
	profile, resolution := ResolveProfile(ProfileRequest{
		BaseProfile:       baseProfile,
		CapabilityProfile: setting.CapabilityProfile,
		ModelName:         modelName,
		ContextWindow:     contextWindow,
		Overrides:         setting.Overrides,
	})
	if setting.Enabled != nil {
		profile.Enabled = *setting.Enabled
	}
	return profile, resolution
}

// LoadProfileWithModel loads the user's stored profile without a configured
// context window (the budget axis follows the model class).
func LoadProfileWithModel(ctx context.Context, store ProfileStore, userID, defaultProfile, modelName string) (*ModelProfile, error) {
	setting, hasSetting := loadUserProfileSetting(ctx, store, userID)
	profile, _ := resolveProfileFromSetting(setting, hasSetting, defaultProfile, modelName, 0)
	return &profile, nil
}

func LoadProfile(ctx context.Context, store ProfileStore, userID, defaultProfile string) (*ModelProfile, error) {
	return LoadProfileWithModel(ctx, store, userID, defaultProfile, "")
}

func (p ModelProfile) DisabledError() error {
	if p.Enabled {
		return nil
	}
	return ErrChatProfileDisabled
}

func applyProfileOverrides(profile *ModelProfile, overrides map[string]any) {
	if len(overrides) == 0 {
		return
	}
	presetUseRouter := profile.UseRouter
	for key, value := range overrides {
		switch key {
		case "max_tools":
			setPositiveInt(value, &profile.MaxTools)
		case "max_tools_per_turn":
			setPositiveInt(value, &profile.MaxToolsPerTurn)
		case "tool_result_limit":
			setPositiveInt(value, &profile.ToolResultLimit)
		case "enable_sql_agent":
			setBool(value, &profile.EnableSQLAgent)
		case "few_shot_count":
			setNonNegativeInt(value, &profile.FewShotCount)
		case "system_prompt_mode":
			setString(value, &profile.SystemPromptMode)
		case "max_context_tokens":
			if value != nil {
				if v, ok := parseIntValue(value); ok && v > 0 {
					profile.MaxContextTokens = v
					profile.HasContextTokenOverride = true
				}
			}
		case "history_messages":
			setPositiveInt(value, &profile.HistoryMessages)
		case "temperature":
			setFloat(value, &profile.Temperature)
		case "top_p":
			setFloat(value, &profile.TopP)
		case "presence_penalty":
			setFloat(value, &profile.PresencePenalty)
		case "max_response_tokens":
			setPositiveInt(value, &profile.MaxResponseTokens)
		case "max_hops":
			if v, ok := parseIntValue(value); ok && v >= MaxHopsOverrideMin && v <= MaxHopsOverrideMax {
				profile.MaxHops = v
			}
		}
	}
	applyToolExposureOverride(profile, overrides, presetUseRouter)
}

// applyToolExposureOverride resolves tool_exposure and the legacy use_router
// flag of stored overrides. An explicit tool_exposure wins and also drives
// the legacy UseRouter flag the planner still reads (auto keeps the preset
// value). Without one, a stored use_router maps to full (false) or auto
// (true). max_tools never changes the mode.
func applyToolExposureOverride(profile *ModelProfile, overrides map[string]any, presetUseRouter bool) {
	if mode, ok := overrides["tool_exposure"].(string); ok && IsValidToolExposure(mode) {
		profile.ToolExposure = mode
		switch mode {
		case ToolExposureFull:
			profile.UseRouter = false
		case ToolExposureIndex, ToolExposureDomains:
			profile.UseRouter = true
		default:
			profile.UseRouter = presetUseRouter
		}
		return
	}
	if useRouter, ok := overrides["use_router"].(bool); ok {
		profile.UseRouter = useRouter
		if useRouter {
			profile.ToolExposure = ToolExposureAuto
		} else {
			profile.ToolExposure = ToolExposureFull
		}
	}
}

func parseIntValue(value any) (int, bool) {
	switch v := value.(type) {
	case int:
		return v, true
	case int32:
		return int(v), true
	case int64:
		return int(v), true
	case float64:
		asInt := int(v)
		return asInt, v == float64(asInt)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n), true
		}
	}
	return 0, false
}

func setPositiveInt(value any, dst *int) {
	if v, ok := parseIntValue(value); ok && v > 0 {
		*dst = v
	}
}

func setNonNegativeInt(value any, dst *int) {
	if v, ok := parseIntValue(value); ok && v >= 0 {
		*dst = v
	}
}

func setBool(value any, dst *bool) {
	if v, ok := value.(bool); ok {
		*dst = v
	}
}

func setString(value any, dst *string) {
	if v, ok := value.(string); ok {
		*dst = v
	}
}

func setFloat(value any, dst *float64) {
	switch v := value.(type) {
	case int:
		*dst = float64(v)
	case int32:
		*dst = float64(v)
	case int64:
		*dst = float64(v)
	case float32:
		*dst = float64(v)
	case float64:
		*dst = v
	case json.Number:
		if n, err := v.Float64(); err == nil {
			*dst = n
		}
	}
}
