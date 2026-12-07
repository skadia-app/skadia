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

type ModelProfile struct {
	Enabled                 bool    `json:"enabled"`
	MaxTools                int     `json:"max_tools"`
	UseRouter               bool    `json:"use_router"`
	MaxToolsPerTurn         int     `json:"max_tools_per_turn"`
	ToolResultLimit         int     `json:"tool_result_limit"`
	EnableSQLAgent          bool    `json:"enable_sql_agent"`
	FewShotCount            int     `json:"few_shot_count"`
	SystemPromptMode        string  `json:"system_prompt_mode"`
	MaxContextTokens        int     `json:"max_context_tokens"`
	HistoryMessages         int     `json:"history_messages"`
	Temperature             float64 `json:"temperature"`
	TopP                    float64 `json:"top_p"`
	PresencePenalty         float64 `json:"presence_penalty"`
	MaxResponseTokens       int     `json:"max_response_tokens"`
	HasContextTokenOverride bool    `json:"-"`
}

var defaultProfiles = map[string]ModelProfile{
	"tiny": {
		Enabled: true, MaxTools: 4, UseRouter: true, MaxToolsPerTurn: 1, ToolResultLimit: 5,
		EnableSQLAgent: false, FewShotCount: 3, SystemPromptMode: "compact",
		MaxContextTokens: 4096, HistoryMessages: 5,
		Temperature: 0.2, TopP: 0.8, PresencePenalty: 0.3, MaxResponseTokens: 1000,
	},
	"small": {
		Enabled: true, MaxTools: 6, UseRouter: true, MaxToolsPerTurn: 3, ToolResultLimit: 12,
		EnableSQLAgent: true, FewShotCount: 3, SystemPromptMode: "compact",
		MaxContextTokens: 12000, HistoryMessages: 10,
		Temperature: 0.3, TopP: 0.9, PresencePenalty: 0.3, MaxResponseTokens: 3000,
	},
	"medium": {
		Enabled: true, MaxTools: 10, UseRouter: true, MaxToolsPerTurn: 4, ToolResultLimit: 15,
		EnableSQLAgent: true, FewShotCount: 2, SystemPromptMode: "standard",
		MaxContextTokens: 32000, HistoryMessages: 20,
		Temperature: 0.5, TopP: 0.9, PresencePenalty: 0.4, MaxResponseTokens: 6000,
	},
	"large": {
		Enabled: true, MaxTools: 20, UseRouter: false, MaxToolsPerTurn: 5, ToolResultLimit: 50,
		EnableSQLAgent: true, FewShotCount: 0, SystemPromptMode: "rich",
		MaxContextTokens: 128000, HistoryMessages: 30,
		Temperature: 0.7, TopP: 0.95, PresencePenalty: 0.5, MaxResponseTokens: 12000,
	},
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

type ProfileDefaults struct {
	DefaultProfile      string                  `json:"default_profile"`
	AutoResolvedProfile string                  `json:"auto_resolved_profile,omitempty"`
	ActiveContextWindow *int                    `json:"active_context_window,omitempty"`
	Presets             map[string]ModelProfile `json:"presets"`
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

func GetProfile(profileName, modelName string, overrides map[string]any) ModelProfile {
	if profileName == "auto" || profileName == "custom" {
		if strings.TrimSpace(modelName) == "" {
			profileName = "small"
		} else {
			profileName = DetectModelSize(modelName)
		}
	}

	profile, ok := defaultProfiles[profileName]
	if !ok {
		profile = defaultProfiles["small"]
	}

	applyProfileOverrides(&profile, overrides)
	return profile
}

type userProfileSetting struct {
	Enabled     *bool          `json:"enabled"`
	BaseProfile string         `json:"base_profile"`
	Overrides   map[string]any `json:"overrides"`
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

func resolveProfileFromSetting(setting userProfileSetting, hasSetting bool, defaultProfile, modelName string) ModelProfile {
	if defaultProfile == "" {
		defaultProfile = "auto"
	}
	if !hasSetting {
		return GetProfile(defaultProfile, modelName, nil)
	}
	baseProfile := setting.BaseProfile
	if baseProfile == "" {
		baseProfile = defaultProfile
	}
	profile := GetProfile(baseProfile, modelName, setting.Overrides)
	if setting.Enabled != nil {
		profile.Enabled = *setting.Enabled
	}
	return profile
}

func LoadProfileWithModel(ctx context.Context, store ProfileStore, userID, defaultProfile, modelName string) (*ModelProfile, error) {
	setting, hasSetting := loadUserProfileSetting(ctx, store, userID)
	profile := resolveProfileFromSetting(setting, hasSetting, defaultProfile, modelName)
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
	for key, value := range overrides {
		switch key {
		case "max_tools":
			setPositiveInt(value, &profile.MaxTools)
		case "use_router":
			setBool(value, &profile.UseRouter)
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
