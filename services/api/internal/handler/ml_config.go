package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetMLSystemSettings returns ML system-wide settings (nightly jobs config).
//
// GET /api/v1/settings/ml
func (h *Handler) GetMLSystemSettings(w http.ResponseWriter, r *http.Request) {
	rows, err := h.DB.Pool.Query(r.Context(),
		"SELECT setting_key, value_json FROM ml_system_settings ORDER BY setting_key")
	if err != nil {
		slog.Error("get ml system settings failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get ML settings", r.URL.Path)
		return
	}
	defer rows.Close()

	result := map[string]any{}
	for rows.Next() {
		var key string
		var valueJSON []byte
		if err := rows.Scan(&key, &valueJSON); err != nil {
			continue
		}
		var val any
		_ = json.Unmarshal(valueJSON, &val)
		result[key] = val
	}

	httputil.WriteJSON(w, http.StatusOK, result)
}

// validMLSystemSettingKeys is the allowlist of accepted system-level ML setting keys.
var validMLSystemSettingKeys = map[string]bool{
	"nightly_feature_engineering":   true,
	"nightly_tsfm_analysis":         true,
	"nightly_changepoint_detection": true,
}

// PutMLSystemSetting updates a single ML system setting.
//
// PUT /api/v1/settings/ml/{key}
func (h *Handler) PutMLSystemSetting(w http.ResponseWriter, r *http.Request) {
	key := chi.URLParam(r, "key")
	if key == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "missing setting key", r.URL.Path)
		return
	}
	if !validMLSystemSettingKeys[key] {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid setting key", r.URL.Path)
		return
	}

	body, ok := httputil.DecodeJSON[any](w, r)
	if !ok {
		return
	}

	valueJSON, err := json.Marshal(body)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to marshal value", r.URL.Path)
		return
	}

	_, err = h.DB.Pool.Exec(r.Context(),
		`INSERT INTO ml_system_settings (setting_key, value_json)
		 VALUES ($1, $2)
		 ON CONFLICT (setting_key) DO UPDATE SET value_json = EXCLUDED.value_json`,
		key, valueJSON)
	if err != nil {
		slog.Error("put ml system setting failed", "key", key, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to save ML setting", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}

func validateMLUserSetting(key string, body any) error {
	if key != "chat_profile" {
		return nil
	}
	record, ok := body.(map[string]any)
	if !ok {
		return fmt.Errorf("chat_profile must be an object")
	}
	if rawEnabled, exists := record["enabled"]; exists {
		if _, ok := rawEnabled.(bool); !ok {
			return fmt.Errorf("enabled must be a boolean")
		}
	}
	if rawBase, exists := record["base_profile"]; exists {
		base, ok := rawBase.(string)
		if !ok {
			return fmt.Errorf("base_profile must be a string")
		}
		switch base {
		case "", "auto", "tiny", "small", "medium", "large", "custom":
		default:
			return fmt.Errorf("invalid base_profile %q", base)
		}
	}
	if rawCapability, exists := record["capability_profile"]; exists {
		capability, ok := rawCapability.(string)
		if !ok {
			return fmt.Errorf("capability_profile must be a string")
		}
		if capability != "" && !agent.IsConcreteProfile(capability) {
			return fmt.Errorf("invalid capability_profile %q", capability)
		}
	}
	rawOverrides, hasOverrides := record["overrides"]
	if !hasOverrides || rawOverrides == nil {
		return nil
	}
	overrides, ok := rawOverrides.(map[string]any)
	if !ok {
		return fmt.Errorf("overrides must be an object")
	}

	validateIntRange := func(field string, minVal, maxVal int) error {
		raw, exists := overrides[field]
		if !exists {
			return nil
		}
		value, ok := jsonNumberAsInt(raw)
		if !ok {
			return fmt.Errorf("%s must be an integer", field)
		}
		if value < minVal || value > maxVal {
			return fmt.Errorf("%s must be between %d and %d", field, minVal, maxVal)
		}
		return nil
	}
	validateBoolField := func(field string) error {
		raw, exists := overrides[field]
		if !exists {
			return nil
		}
		if _, ok := raw.(bool); !ok {
			return fmt.Errorf("%s must be a boolean", field)
		}
		return nil
	}
	validateFloatRange := func(field string, minVal, maxVal float64, exclusiveMin bool) error {
		raw, exists := overrides[field]
		if !exists {
			return nil
		}
		value, ok := jsonNumberAsFloat(raw)
		if !ok {
			return fmt.Errorf("%s must be a number", field)
		}
		if exclusiveMin {
			if value <= minVal || value > maxVal {
				return fmt.Errorf("%s must be in (%g, %g]", field, minVal, maxVal)
			}
		} else if value < minVal || value > maxVal {
			return fmt.Errorf("%s must be between %g and %g", field, minVal, maxVal)
		}
		return nil
	}

	if raw, exists := overrides["max_context_tokens"]; exists && raw != nil {
		value, ok := jsonNumberAsInt(raw)
		if !ok {
			return fmt.Errorf("max_context_tokens must be an integer")
		}
		if value < model.LLMContextWindowMin || value > model.LLMContextWindowMax {
			return fmt.Errorf("max_context_tokens must be between %d and %d", model.LLMContextWindowMin, model.LLMContextWindowMax)
		}
	}
	if err := validateIntRange("max_tools", 1, 30); err != nil {
		return err
	}
	// use_router is still accepted from stored and older clients; the agent
	// maps it to tool_exposure when tool_exposure is absent.
	if err := validateBoolField("use_router"); err != nil {
		return err
	}
	if raw, exists := overrides["tool_exposure"]; exists {
		mode, ok := raw.(string)
		if !ok {
			return fmt.Errorf("tool_exposure must be a string")
		}
		if !agent.IsValidToolExposure(mode) {
			return fmt.Errorf("invalid tool_exposure %q", mode)
		}
	}
	if err := validateIntRange("max_hops", agent.MaxHopsOverrideMin, agent.MaxHopsOverrideMax); err != nil {
		return err
	}
	if err := validateIntRange("max_tools_per_turn", 1, 5); err != nil {
		return err
	}
	if err := validateIntRange("tool_result_limit", 3, 50); err != nil {
		return err
	}
	if err := validateBoolField("enable_sql_agent"); err != nil {
		return err
	}
	if err := validateIntRange("few_shot_count", 0, 5); err != nil {
		return err
	}
	if raw, exists := overrides["system_prompt_mode"]; exists {
		mode, ok := raw.(string)
		if !ok {
			return fmt.Errorf("system_prompt_mode must be a string")
		}
		switch mode {
		case "compact", "standard", "rich":
		default:
			return fmt.Errorf("invalid system_prompt_mode %q", mode)
		}
	}
	if err := validateIntRange("history_messages", 5, 30); err != nil {
		return err
	}
	if err := validateIntRange("max_response_tokens", 500, 16000); err != nil {
		return err
	}
	if err := validateFloatRange("temperature", 0, 2, false); err != nil {
		return err
	}
	if err := validateFloatRange("top_p", 0, 1, true); err != nil {
		return err
	}
	if err := validateFloatRange("presence_penalty", -2, 2, false); err != nil {
		return err
	}
	return nil
}

func jsonNumberAsInt(raw any) (int, bool) {
	switch value := raw.(type) {
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return 0, false
		}
		asInt := int(value)
		return asInt, value == float64(asInt)
	case int:
		return value, true
	case int64:
		return int(value), true
	case json.Number:
		n, err := value.Int64()
		if err != nil {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}

func jsonNumberAsFloat(raw any) (float64, bool) {
	switch value := raw.(type) {
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return 0, false
		}
		return value, true
	case int:
		return float64(value), true
	case int64:
		return float64(value), true
	case json.Number:
		f, err := value.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

// GetMLUserSettings returns ML user preferences (notification toggles).
//
// GET /api/v1/settings/ml/user
func (h *Handler) GetMLUserSettings(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	rows, err := h.DB.Pool.Query(r.Context(),
		"SELECT setting_key, value_json FROM ml_user_settings WHERE user_id = $1 ORDER BY setting_key",
		userID)
	if err != nil {
		slog.Error("get ml user settings failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get ML user settings", r.URL.Path)
		return
	}
	defer rows.Close()

	result := map[string]any{}
	for rows.Next() {
		var key string
		var valueJSON []byte
		if err := rows.Scan(&key, &valueJSON); err != nil {
			continue
		}
		var val any
		_ = json.Unmarshal(valueJSON, &val)
		result[key] = val
	}

	httputil.WriteJSON(w, http.StatusOK, result)
}

// GetChatProfileDefaults returns the backend chat profile defaults used by the Go agent.
//
// With a configured tool_agent role the response also carries the two
// profile axes for the user's stored chat profile (budget from the context
// window, capability from the model name or the user's choice).
// auto_resolved_profile is kept for compatibility and equals the model class
// detected from the model name.
//
// GET /api/v1/settings/ml/chat-profile-defaults
func (h *Handler) GetChatProfileDefaults(w http.ResponseWriter, r *http.Request) {
	defaultProfile := "auto"
	if h.Agent != nil {
		defaultProfile = h.Agent.DefaultProfile()
	}
	defaults := agent.ChatProfileDefaults(defaultProfile)
	userID := middleware.GetUserID(r.Context())
	if modelName, contextWindow := h.resolveToolAgentProfileMetadata(r.Context(), userID); modelName != "" {
		window := 0
		if contextWindow != nil {
			window = *contextWindow
		}
		defaults = agent.ResolveChatProfileDefaults(r.Context(), h.DB, userID, defaultProfile, modelName, window)
		defaults.ActiveContextWindow = contextWindow
	}
	httputil.WriteJSON(w, http.StatusOK, defaults)
}

// resolveToolAgentProfileMetadata returns the effective tool_agent model name
// and context window for a user without decrypting any stored API keys.
func (h *Handler) resolveToolAgentProfileMetadata(ctx context.Context, userID string) (string, *int) {
	if h.DB == nil {
		return "", nil
	}
	configs, err := h.DB.GetLLMSystemConfig(ctx)
	if err != nil {
		return "", nil
	}
	var sys *model.LLMSystemConfig
	for i := range configs {
		if configs[i].Role == model.LLMRoleToolAgent {
			sys = &configs[i]
			break
		}
	}
	if sys == nil || !sys.Enabled || sys.ModelName == nil || sys.APIBase == nil || strings.TrimSpace(*sys.APIBase) == "" {
		return "", nil
	}
	modelName := strings.TrimSpace(*sys.ModelName)
	if modelName == "" {
		return "", nil
	}
	fallback := h.llmContextWindowFallback()
	if userID != "" {
		if userConfigs, err := h.DB.GetLLMUserConfig(ctx, userID); err == nil {
			for _, uc := range userConfigs {
				if uc.Role == model.LLMRoleToolAgent && uc.ModelName != nil {
					override := strings.TrimSpace(*uc.ModelName)
					if override != "" && sys.AllowsModelOverrideWithFallback(override, fallback) {
						modelName = override
					}
					break
				}
			}
		}
	}
	cw := sys.EffectiveContextWindow(fallback)
	if cw > 0 {
		return modelName, &cw
	}
	return modelName, nil
}

// validMLUserSettingKeys is the allowlist of accepted user-level ML setting keys.
var validMLUserSettingKeys = map[string]bool{
	"chat_profile":      true,
	"notify_enrichment": true,
	"notify_anomaly":    true,
	"notify_gear":       true,
	"notify_chat":       true,
}

// PutMLUserSetting upserts a single ML user setting.
//
// PUT /api/v1/settings/ml/user/{key}
func (h *Handler) PutMLUserSetting(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	key := chi.URLParam(r, "key")
	if key == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "missing setting key", r.URL.Path)
		return
	}
	if !validMLUserSettingKeys[key] {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid setting key", r.URL.Path)
		return
	}

	body, ok := httputil.DecodeJSON[any](w, r)
	if !ok {
		return
	}
	if err := validateMLUserSetting(key, body); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}

	valueJSON, err := json.Marshal(body)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to marshal value", r.URL.Path)
		return
	}

	_, err = h.DB.Pool.Exec(r.Context(),
		`INSERT INTO ml_user_settings (user_id, setting_key, value_json)
		 VALUES ($1, $2, $3)
		 ON CONFLICT (user_id, setting_key) DO UPDATE SET value_json = EXCLUDED.value_json`,
		userID, key, valueJSON)
	if err != nil {
		slog.Error("put ml user setting failed", "key", key, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to save ML user setting", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}
