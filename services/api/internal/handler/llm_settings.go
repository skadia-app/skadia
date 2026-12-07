package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	agenteval "github.com/skadia-app/skadia/services/api/internal/agent/eval"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/crypto"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetLLMConfig returns the full LLM system configuration.
func (h *Handler) GetLLMConfig(w http.ResponseWriter, r *http.Request) {
	configs, err := h.DB.GetLLMSystemConfig(r.Context())
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get LLM config", r.URL.Path)
		return
	}
	fallback := h.llmContextWindowFallback()
	for i := range configs {
		configs[i].ApprovedOverrideModels = configs[i].ApprovedOverrideModelsWithFallback(fallback)
	}
	httputil.WriteJSON(w, http.StatusOK, configs)
}

// PutLLMConfigRole saves the configuration for a model role.
// Enabled roles become immediately usable while eval_status stays honestly
// "untested" after config changes until an explicit eval is run.
func (h *Handler) PutLLMConfigRole(w http.ResponseWriter, r *http.Request) {
	role := chi.URLParam(r, "role")
	if !model.IsValidLLMRole(role) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid role", r.URL.Path)
		return
	}

	update, ok := httputil.DecodeJSON[model.LLMSystemConfigUpdate](w, r)
	if !ok {
		return
	}

	var encKey *string
	if err := h.prepareLLMSystemConfigUpdate(r.Context(), role, &update); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}

	if update.APIKeyState == model.LLMAPIKeyStateSet {
		enc, err := crypto.Encrypt(strings.TrimSpace(*update.APIKey), h.llmEncryptionKey())
		if err != nil {
			slog.Error("failed to encrypt API key", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to encrypt API key", r.URL.Path)
			return
		}
		encKey = &enc
	}

	if err := h.DB.UpsertLLMSystemConfig(r.Context(), role, update, encKey); err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to save LLM config", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"status": "saved",
	})
}

func (h *Handler) prepareLLMSystemConfigUpdate(ctx context.Context, role string, update *model.LLMSystemConfigUpdate) error {
	update.BackendType = strings.TrimSpace(update.BackendType)
	if !model.IsValidLLMBackendType(update.BackendType) {
		return fmt.Errorf("invalid backend_type")
	}
	if update.APIKeyState == "" {
		return fmt.Errorf("api_key_state is required")
	}
	if !model.IsValidLLMAPIKeyState(update.APIKeyState) {
		return fmt.Errorf("invalid api_key_state")
	}
	if update.APIKeyState == model.LLMAPIKeyStateSet {
		if update.APIKey == nil || strings.TrimSpace(*update.APIKey) == "" {
			return fmt.Errorf("api_key is required when api_key_state is set")
		}
	}
	if update.APIKeyState == model.LLMAPIKeyStateClear && update.APIKey != nil && strings.TrimSpace(*update.APIKey) != "" {
		return fmt.Errorf("api_key must be omitted when api_key_state is clear")
	}
	if update.APIKeyState == model.LLMAPIKeyStateUnchanged && update.APIKey != nil && strings.TrimSpace(*update.APIKey) != "" {
		return fmt.Errorf("api_key_state must be set when api_key is provided")
	}
	if update.Enabled && update.BackendType == model.LLMBackendDisabled {
		return fmt.Errorf("enabled LLM role requires a direct backend_type")
	}
	if update.BackendType == model.LLMBackendDisabled && update.APIKeyState == model.LLMAPIKeyStateSet {
		return fmt.Errorf("disabled LLM role must not store an api_key")
	}

	policy := h.llmEndpointPolicy()
	if update.BackendType == model.LLMBackendDisabled {
		update.APIBase = nil
		update.ModelName = nil
		update.ContextWindow = nil
		update.ContextWindowSet = true
		update.APIKey = nil
		update.APIKeyState = model.LLMAPIKeyStateClear
	} else {
		if update.APIBase == nil {
			return fmt.Errorf("api_base is required")
		}
		normalized, err := model.ValidateLLMAPIBaseWithPolicy(ctx, update.BackendType, *update.APIBase, policy)
		if err != nil {
			return err
		}
		update.APIBase = &normalized
		if update.ModelName != nil {
			modelName := strings.TrimSpace(*update.ModelName)
			update.ModelName = &modelName
		}
		if update.Enabled && (update.ModelName == nil || *update.ModelName == "") {
			return fmt.Errorf("model_name is required for enabled LLM roles")
		}
		if update.ContextWindow != nil {
			if *update.ContextWindow < model.LLMContextWindowMin || *update.ContextWindow > model.LLMContextWindowMax {
				return fmt.Errorf("context_window must be between %d and %d", model.LLMContextWindowMin, model.LLMContextWindowMax)
			}
		}
	}

	if update.APIKeyState == model.LLMAPIKeyStateUnchanged {
		carries, err := updateCarriesOldKeyAcrossProviderBase(ctx, h, role, *update)
		if err != nil {
			return err
		}
		if carries {
			return fmt.Errorf("api_key_state must be set or clear when backend_type or api_base changes from a role with a stored key")
		}
	}

	return nil
}

func updateCarriesOldKeyAcrossProviderBase(ctx context.Context, h *Handler, role string, update model.LLMSystemConfigUpdate) (bool, error) {
	configs, err := h.DB.GetLLMSystemConfig(ctx)
	if err != nil {
		return false, fmt.Errorf("get current LLM config before key-state validation: %w", err)
	}
	policy := h.llmEndpointPolicy()
	for _, current := range configs {
		if current.Role != role || !current.HasAPIKey {
			continue
		}
		return current.BackendType != update.BackendType ||
			normalizedAPIBaseString(current.BackendType, current.APIBase, policy) != normalizedAPIBaseString(update.BackendType, update.APIBase, policy), nil
	}
	return false, nil
}

func normalizedAPIBaseString(backendType string, apiBase *string, policy *model.LLMEndpointPolicy) string {
	if apiBase == nil {
		return ""
	}
	normalized, err := model.NormalizeLLMAPIBaseWithPolicy(backendType, *apiBase, policy)
	if err != nil {
		return strings.TrimSpace(*apiBase)
	}
	return normalized
}

func (h *Handler) llmContextWindowFallback() int {
	if h == nil || h.Config == nil {
		return 0
	}
	return h.Config.LLMContextWindow
}

func (h *Handler) llmEncryptionKey() string {
	if h == nil || h.Config == nil {
		return ""
	}
	return h.Config.LLMEncryptionKey
}

func (h *Handler) llmEndpointPolicy() *model.LLMEndpointPolicy {
	if h == nil || h.Config == nil {
		return nil
	}
	return h.Config.LLMEndpointPolicy
}

// resolveAdminLLMKey returns a provided plaintext key or, when empty and a
// valid role is supplied on a POST admin endpoint, decrypts the stored key ONLY
// if both backend_type and canonical api_base match the stored configuration.
func (h *Handler) resolveAdminLLMKey(ctx context.Context, role, backendType, normalizedAPIBase string, providedKey *string) (string, error) {
	if providedKey != nil && strings.TrimSpace(*providedKey) != "" {
		return strings.TrimSpace(*providedKey), nil
	}
	role = strings.TrimSpace(role)
	if role == "" || !model.IsValidLLMRole(role) || h.DB == nil {
		return "", nil
	}
	configs, err := h.DB.GetLLMSystemConfig(ctx)
	if err != nil {
		return "", fmt.Errorf("get stored LLM config: %w", err)
	}
	policy := h.llmEndpointPolicy()
	for _, cfg := range configs {
		if cfg.Role != role || !cfg.HasAPIKey {
			continue
		}
		if cfg.BackendType != backendType {
			return "", nil
		}
		if normalizedAPIBaseString(cfg.BackendType, cfg.APIBase, policy) != normalizedAPIBase {
			return "", nil
		}
		enc, err := h.DB.GetLLMAPIKeyEnc(ctx, role)
		if err != nil {
			return "", fmt.Errorf("get stored LLM api key: %w", err)
		}
		if strings.TrimSpace(enc) == "" {
			return "", nil
		}
		dec, err := crypto.Decrypt(enc, h.llmEncryptionKey())
		if err != nil {
			return "", fmt.Errorf("decrypt stored LLM api key: %w", err)
		}
		return dec, nil
	}
	return "", nil
}

// PatchLLMConfigEvalWaiver records an explicit admin acknowledgment for a role
// whose eval failed, preserving the failed eval report details.
func (h *Handler) PatchLLMConfigEvalWaiver(w http.ResponseWriter, r *http.Request) {
	role := chi.URLParam(r, "role")
	if !model.IsValidLLMRole(role) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid role", r.URL.Path)
		return
	}
	var req struct {
		AdminReason string `json:"admin_reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON", r.URL.Path)
		return
	}
	reason := strings.TrimSpace(req.AdminReason)
	if reason == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "admin_reason is required", r.URL.Path)
		return
	}
	configs, err := h.DB.GetLLMSystemConfig(r.Context())
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get LLM config", r.URL.Path)
		return
	}
	var current *model.LLMSystemConfig
	for i := range configs {
		if configs[i].Role == role {
			current = &configs[i]
			break
		}
	}
	if current == nil || !current.Enabled {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "role is not configured", r.URL.Path)
		return
	}
	if current.EvalStatus != model.LLMEvalStatusFailed {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "eval waiver is only applicable after a failed eval", r.URL.Path)
		return
	}
	identity, ok := current.CurrentEvalIdentityWithFallback(h.llmContextWindowFallback())
	if !ok {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "role configuration is incomplete", r.URL.Path)
		return
	}
	report := make(map[string]any, len(current.EvalReport)+4)
	maps.Copy(report, current.EvalReport)
	// Strip model_evals so UpdateLLMEvalResult preserves any concurrent alternate-model evals under FOR UPDATE.
	delete(report, "model_evals")
	report["status"] = model.LLMEvalStatusWaived
	report["identity"] = identity
	report["admin_reason"] = reason
	report["waived_at"] = time.Now().UTC().Format(time.RFC3339)

	if err := h.DB.UpdateLLMEvalWaiver(r.Context(), role, report); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httputil.WriteError(w, http.StatusConflict, "Conflict", "role configuration or eval status changed before waiver could be saved", r.URL.Path)
			return
		}
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to save eval waiver", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"status": "waived",
	})
}

func (h *Handler) PostLLMConfigEval(w http.ResponseWriter, r *http.Request) {
	role := chi.URLParam(r, "role")
	if !model.IsValidLLMRole(role) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid role", r.URL.Path)
		return
	}
	var req struct {
		ModelName string `json:"model_name"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON", r.URL.Path)
			return
		}
	}
	modelNameOverride := strings.TrimSpace(r.URL.Query().Get("model_name"))
	if strings.TrimSpace(req.ModelName) != "" {
		modelNameOverride = strings.TrimSpace(req.ModelName)
	}
	if len(modelNameOverride) > 200 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "model_name must be at most 200 characters", r.URL.Path)
		return
	}
	modelNameOverride, err := h.normalizeEvalModelOverride(r.Context(), role, modelNameOverride)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get LLM config", r.URL.Path)
		return
	}
	headersFlushed := flushLongEvalHeaders(w, r)
	policy := h.llmEndpointPolicy()
	httpClient := llmwire.NewSSRFProtectedHTTPClientWithPolicy(60*time.Second, policy)
	defer httpClient.CloseIdleConnections()
	runner := agenteval.NewRunner(h.DB, agenteval.WireClient{HTTPClient: httpClient}, agenteval.RunnerOptions{
		EncryptionKey:         h.llmEncryptionKey(),
		ModelNameOverride:     modelNameOverride,
		ContextWindowFallback: h.llmContextWindowFallback(),
		EndpointPolicy:        policy,
	})
	report, err := runner.Run(r.Context(), role)
	if err != nil {
		if headersFlushed {
			writeLongEvalJSON(w, map[string]any{
				"status":    model.LLMEvalStatusFailed,
				"completed": true,
				"error":     err.Error(),
			})
			return
		}
		httputil.WriteError(w, http.StatusBadGateway, "Bad Gateway", err.Error(), r.URL.Path)
		return
	}
	if headersFlushed {
		writeLongEvalJSON(w, report)
	} else {
		httputil.WriteJSON(w, http.StatusOK, report)
	}
}

func (h *Handler) normalizeEvalModelOverride(ctx context.Context, role, modelNameOverride string) (string, error) {
	modelNameOverride = strings.TrimSpace(modelNameOverride)
	if modelNameOverride == "" {
		return "", nil
	}
	configs, err := h.DB.GetLLMSystemConfig(ctx)
	if err != nil {
		return "", err
	}
	for _, cfg := range configs {
		if cfg.Role == role && cfg.ModelName != nil && strings.TrimSpace(*cfg.ModelName) == modelNameOverride {
			// Evaluating the active primary model should run as the primary role eval.
			return "", nil
		}
	}
	return modelNameOverride, nil
}

func flushLongEvalHeaders(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Query().Get("flush") != "1" {
		return false
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("\n"))
	flusher.Flush()
	return true
}

func writeLongEvalJSON(w http.ResponseWriter, data any) {
	if err := json.NewEncoder(w).Encode(data); err != nil {
		slog.Error("failed to encode long eval JSON response", "error", err)
	}
}

// GetLLMModels returns available models for a backend without stored-key reuse
// (unauthenticated local/public discovery; use POST /admin/llm-config/models
// for authenticated cloud discovery or stored-key fallback).
func (h *Handler) GetLLMModels(w http.ResponseWriter, r *http.Request) {
	backend := strings.TrimSpace(r.URL.Query().Get("backend"))
	apiBase := strings.TrimSpace(r.URL.Query().Get("api_base"))
	if backend == "" {
		backend = model.LLMBackendOllama
	}
	if apiBase == "" && backend == model.LLMBackendOllama {
		apiBase = "http://ollama:11434"
	}
	if !model.IsValidLLMBackendType(backend) || !model.IsDirectLLMBackendType(backend) {
		httputil.WriteJSON(w, http.StatusOK, []model.LLMModelInfo{})
		return
	}

	policy := h.llmEndpointPolicy()
	normalized, err := model.NormalizeLLMAPIBaseWithPolicy(backend, apiBase, policy)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}

	client := llmwire.NewSSRFProtectedHTTPClientWithPolicy(15*time.Second, policy)
	defer client.CloseIdleConnections()
	provider, err := llmwire.NewProviderClient(backend, normalized, "", client)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}
	models, err := provider.ListModels(r.Context())
	if err != nil {
		httputil.WriteError(w, http.StatusBadGateway, "Bad Gateway", err.Error(), r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, models)
}

// PostLLMModels discovers available models for any direct LLM backend (Ollama,
// llama-server, OpenAI-compatible, or Anthropic), optionally reusing the stored
// encrypted key when role + backend_type + canonical api_base match.
func (h *Handler) PostLLMModels(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Role        string  `json:"role,omitempty"`
		BackendType string  `json:"backend_type"`
		APIBase     string  `json:"api_base"`
		APIKey      *string `json:"api_key,omitempty"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON", r.URL.Path)
		return
	}
	req.BackendType = strings.TrimSpace(req.BackendType)
	if !model.IsValidLLMBackendType(req.BackendType) || !model.IsDirectLLMBackendType(req.BackendType) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid backend_type", r.URL.Path)
		return
	}

	policy := h.llmEndpointPolicy()
	normalized, err := model.NormalizeLLMAPIBaseWithPolicy(req.BackendType, req.APIBase, policy)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}

	apiKey, err := h.resolveAdminLLMKey(r.Context(), req.Role, req.BackendType, normalized, req.APIKey)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to resolve LLM API key", r.URL.Path)
		return
	}

	client := llmwire.NewSSRFProtectedHTTPClientWithPolicy(15*time.Second, policy)
	defer client.CloseIdleConnections()
	provider, err := llmwire.NewProviderClient(req.BackendType, normalized, apiKey, client)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}
	models, err := provider.ListModels(r.Context())
	if err != nil {
		httputil.WriteError(w, http.StatusBadGateway, "Bad Gateway", err.Error(), r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, models)
}

// TestLLMConnection tests connectivity to an LLM backend, optionally reusing
// the stored encrypted key when role + backend_type + canonical api_base match.
func (h *Handler) TestLLMConnection(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Role        string  `json:"role,omitempty"`
		BackendType string  `json:"backend_type"`
		APIBase     string  `json:"api_base"`
		ModelName   string  `json:"model_name"`
		APIKey      *string `json:"api_key,omitempty"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON", r.URL.Path)
		return
	}

	start := time.Now()
	result := model.LLMTestResult{}
	req.BackendType = strings.TrimSpace(req.BackendType)

	if !model.IsValidLLMBackendType(req.BackendType) || !model.IsDirectLLMBackendType(req.BackendType) {
		result.MessageCode = "unknown_backend_type"
		result.LatencyMs = time.Since(start).Milliseconds()
		httputil.WriteJSON(w, http.StatusOK, result)
		return
	}

	policy := h.llmEndpointPolicy()
	testAPIBase, err := model.NormalizeLLMAPIBaseWithPolicy(req.BackendType, req.APIBase, policy)
	if err != nil {
		result.MessageCode = "invalid_url"
		result.Message = err.Error()
		result.LatencyMs = time.Since(start).Milliseconds()
		httputil.WriteJSON(w, http.StatusOK, result)
		return
	}
	if llmAPIBaseHostWasRewrittenForContainer(req.APIBase, testAPIBase) {
		result.WarningCode = "localhost_rewritten_for_container"
	}

	apiKey, err := h.resolveAdminLLMKey(r.Context(), req.Role, req.BackendType, testAPIBase, req.APIKey)
	if err != nil {
		result.MessageCode = "connection_failed"
		result.Message = "failed to resolve stored API key"
		result.LatencyMs = time.Since(start).Milliseconds()
		httputil.WriteJSON(w, http.StatusOK, result)
		return
	}

	client := llmwire.NewSSRFProtectedHTTPClientWithPolicy(10*time.Second, policy)
	defer client.CloseIdleConnections()
	provider, err := llmwire.NewProviderClient(req.BackendType, testAPIBase, apiKey, client)
	if err != nil {
		result.MessageCode = "unknown_backend_type"
		result.LatencyMs = time.Since(start).Milliseconds()
		httputil.WriteJSON(w, http.StatusOK, result)
		return
	}

	check, _ := provider.CheckConnection(r.Context())
	result.Success = check.Success
	result.MessageCode = check.MessageCode
	result.Message = check.Message
	result.LatencyMs = time.Since(start).Milliseconds()
	httputil.WriteJSON(w, http.StatusOK, result)
}

// DeleteLLMModelEval removes an alternate model eval record from a role.
//
// DELETE /api/v1/admin/llm-config/{role}/model-evals?model_name=<name>
func (h *Handler) DeleteLLMModelEval(w http.ResponseWriter, r *http.Request) {
	role := chi.URLParam(r, "role")
	if !model.IsValidLLMRole(role) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid role", r.URL.Path)
		return
	}
	modelName := strings.TrimSpace(r.URL.Query().Get("model_name"))
	if modelName == "" || len(modelName) > 200 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "model_name query parameter is required (max 200 chars)", r.URL.Path)
		return
	}
	if err := h.DB.DeleteLLMModelEvalResult(r.Context(), role, modelName); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "LLM role config not found", r.URL.Path)
			return
		}
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete model eval", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// PatchLLMUserConfig saves the model override for a user.
func (h *Handler) PatchLLMUserConfig(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	var req struct {
		Role      string  `json:"role"`
		ModelName *string `json:"model_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON", r.URL.Path)
		return
	}
	if req.Role != model.LLMRoleToolAgent {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "user model override is only supported for tool_agent", r.URL.Path)
		return
	}
	var normalizedModel *string
	if req.ModelName != nil {
		trimmed := strings.TrimSpace(*req.ModelName)
		if trimmed != "" {
			normalizedModel = &trimmed
		}
	}
	if normalizedModel != nil {
		configs, err := h.DB.GetLLMSystemConfig(r.Context())
		if err != nil {
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get LLM config", r.URL.Path)
			return
		}
		var system *model.LLMSystemConfig
		for i := range configs {
			if configs[i].Role == req.Role {
				system = &configs[i]
				break
			}
		}
		if system == nil || !system.Enabled {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "model override is not released for this role", r.URL.Path)
			return
		}
		if system.ModelName != nil && strings.TrimSpace(*system.ModelName) == *normalizedModel {
			// Selecting the active system default clears the override instead of pinning it.
			normalizedModel = nil
		} else if !system.AllowsModelOverrideWithFallback(*normalizedModel, h.llmContextWindowFallback()) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "model override is not released for this role", r.URL.Path)
			return
		}
	}
	if err := h.DB.UpsertLLMUserConfig(r.Context(), userID, req.Role, normalizedModel); err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to save user LLM config", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}

// GetLLMUserOptions returns approved user-selectable model options for tool_agent
// without exposing system credentials, endpoints, or eval report internals.
//
// GET /api/v1/user/llm-config/options
func (h *Handler) GetLLMUserOptions(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	systemConfigs, err := h.DB.GetLLMSystemConfig(r.Context())
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get LLM config", r.URL.Path)
		return
	}
	var sys *model.LLMSystemConfig
	for i := range systemConfigs {
		if systemConfigs[i].Role == model.LLMRoleToolAgent {
			sys = &systemConfigs[i]
			break
		}
	}
	if sys == nil || !sys.Enabled || sys.ModelName == nil || strings.TrimSpace(*sys.ModelName) == "" {
		httputil.WriteJSON(w, http.StatusOK, []model.UserLLMRoleOption{})
		return
	}

	userConfigs, err := h.DB.GetLLMUserConfig(r.Context(), userID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get user LLM config", r.URL.Path)
		return
	}

	defaultModel := strings.TrimSpace(*sys.ModelName)
	fallback := h.llmContextWindowFallback()
	approved := sys.ApprovedOverrideModelsWithFallback(fallback)
	if approved == nil {
		approved = []string{}
	}

	var selectedModel *string
	selectedValid := true
	for _, uc := range userConfigs {
		if uc.Role != model.LLMRoleToolAgent || uc.ModelName == nil {
			continue
		}
		trimmed := strings.TrimSpace(*uc.ModelName)
		if trimmed == "" || trimmed == defaultModel {
			break
		}
		selectedModel = &trimmed
		selectedValid = sys.AllowsModelOverrideWithFallback(trimmed, fallback)
		break
	}

	httputil.WriteJSON(w, http.StatusOK, []model.UserLLMRoleOption{{
		Role:               model.LLMRoleToolAgent,
		DefaultModel:       defaultModel,
		SelectedModel:      selectedModel,
		SelectedModelValid: selectedValid,
		ApprovedModels:     approved,
	}})
}

// GetLLMUserConfig returns user overrides.
func (h *Handler) GetLLMUserConfig(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	configs, err := h.DB.GetLLMUserConfig(r.Context(), userID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get user LLM config", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, configs)
}

func llmAPIBaseHostWasRewrittenForContainer(raw, normalized string) bool {
	before, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	after, err := url.Parse(strings.TrimSpace(normalized))
	if err != nil {
		return false
	}
	switch model.NormalizeLLMHostname(before.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
		return strings.EqualFold(after.Hostname(), "host.containers.internal")
	default:
		return false
	}
}
