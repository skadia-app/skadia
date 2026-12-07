package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/crypto"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var (
	ErrLLMRoleInvalid     = errors.New("llm role invalid")
	ErrLLMRoleDisabled    = errors.New("llm role disabled")
	ErrLLMRoleNotApproved = errors.New("llm role not approved")
	ErrLLMRoleIncomplete  = errors.New("llm role incomplete")
)

type llmResolveError struct {
	sentinel error
	message  string
}

func (e *llmResolveError) Error() string { return e.message }
func (e *llmResolveError) Unwrap() error { return e.sentinel }

func wrapLLMResolveError(sentinel error, format string, args ...any) error {
	return &llmResolveError{
		sentinel: sentinel,
		message:  fmt.Sprintf(format, args...),
	}
}

type LLMConfig struct {
	BaseURL        string
	APIKey         string
	Model          string
	BackendType    string
	ContextWindow  int
	EndpointPolicy *model.LLMEndpointPolicy
}

type LLMResolverConfig struct {
	BaseURL        string
	APIKey         string
	Model          string
	ContextWindow  int
	EncryptionKey  string
	EndpointPolicy *model.LLMEndpointPolicy
}

type LLMConfigStore interface {
	GetLLMSystemConfig(ctx context.Context) ([]model.LLMSystemConfig, error)
	GetLLMAPIKeyEnc(ctx context.Context, role string) (string, error)
	GetLLMUserConfig(ctx context.Context, userID string) ([]model.LLMUserConfig, error)
}

type LLMResolver struct {
	store LLMConfigStore
	cfg   LLMResolverConfig
}

func NewLLMResolver(store LLMConfigStore, cfg LLMResolverConfig) *LLMResolver {
	return &LLMResolver{store: store, cfg: cfg}
}

func (c LLMConfig) SupportsStreamingUsage() bool {
	return c.BackendType == model.LLMBackendOpenAI || c.BackendType == model.LLMBackendAnthropic
}

func (c LLMConfig) SupportsParallelToolControl() bool {
	return c.BackendType == model.LLMBackendOpenAI || c.BackendType == model.LLMBackendAnthropic
}

func (r *LLMResolver) Resolve(ctx context.Context, userID, role string) (LLMConfig, error) {
	if strings.TrimSpace(role) == "" {
		role = model.LLMRoleToolAgent
	}
	if !model.IsValidLLMRole(role) {
		return LLMConfig{}, wrapLLMResolveError(ErrLLMRoleInvalid, "invalid LLM role %q", role)
	}

	systemConfigs, err := r.store.GetLLMSystemConfig(ctx)
	if err != nil {
		return LLMConfig{}, fmt.Errorf("get system llm config: %w", err)
	}
	var system *model.LLMSystemConfig
	for _, cfg := range systemConfigs {
		if cfg.Role == role {
			system = &cfg
			break
		}
	}
	if system == nil || !system.Enabled {
		return LLMConfig{}, wrapLLMResolveError(ErrLLMRoleDisabled, "KI-Rolle %q ist nicht aktiviert. Bitte in den KI-Einstellungen eine Verbindung speichern", role)
	}
	if system.APIBase == nil || strings.TrimSpace(*system.APIBase) == "" || system.ModelName == nil || strings.TrimSpace(*system.ModelName) == "" {
		return LLMConfig{}, wrapLLMResolveError(ErrLLMRoleIncomplete, "KI-Rolle %q ist unvollständig. Bitte API-Basis-URL und Modell in den KI-Einstellungen speichern", role)
	}
	baseURL, err := model.NormalizeLLMAPIBaseWithPolicy(system.BackendType, *system.APIBase, r.cfg.EndpointPolicy)
	if err != nil {
		return LLMConfig{}, wrapLLMResolveError(ErrLLMRoleIncomplete, "LLM role %q has invalid api_base: %v", role, err)
	}
	contextWindow := r.cfg.ContextWindow
	if system.ContextWindow != nil {
		contextWindow = *system.ContextWindow
	}

	resolved := LLMConfig{
		BaseURL:        baseURL,
		Model:          strings.TrimSpace(*system.ModelName),
		BackendType:    system.BackendType,
		ContextWindow:  contextWindow,
		EndpointPolicy: r.cfg.EndpointPolicy,
	}
	if system.HasAPIKey {
		enc, err := r.store.GetLLMAPIKeyEnc(ctx, role)
		if err != nil {
			return LLMConfig{}, fmt.Errorf("get system llm api key: %w", err)
		}
		if strings.TrimSpace(enc) == "" {
			return LLMConfig{}, wrapLLMResolveError(ErrLLMRoleIncomplete, "LLM role %q is marked with an API key but no key is available", role)
		}
		dec, err := crypto.Decrypt(enc, r.cfg.EncryptionKey)
		if err != nil {
			return LLMConfig{}, fmt.Errorf("decrypt system llm api key: %w", err)
		}
		resolved.APIKey = dec
	}

	userConfigs, err := r.store.GetLLMUserConfig(ctx, userID)
	if err != nil {
		return LLMConfig{}, fmt.Errorf("get user llm config: %w", err)
	}
	for _, cfg := range userConfigs {
		if cfg.Role == role && cfg.ModelName != nil && strings.TrimSpace(*cfg.ModelName) != "" {
			overrideModel := strings.TrimSpace(*cfg.ModelName)
			if !system.AllowsModelOverrideWithFallback(overrideModel, r.cfg.ContextWindow) {
				slog.Warn("stored user LLM model override is no longer approved; falling back to system default",
					"role", role,
					"override_model", overrideModel,
					"default_model", resolved.Model,
				)
				break
			}
			resolved.Model = overrideModel
			break
		}
	}

	return resolved, nil
}
