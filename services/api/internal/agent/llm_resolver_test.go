package agent

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
	"github.com/skadia-app/skadia/services/api/internal/secretstore/secretstoretest"
)

var testSecrets = secretstoretest.Ring(1)

// sealedKeys returns the stored API key of the tool agent role.
func sealedKeys(t *testing.T, backendType, apiBase, key string) map[string]string {
	t.Helper()
	place, err := model.LLMKeyBinding(model.LLMRoleToolAgent, backendType, &apiBase)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := testSecrets.Seal(place, key)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{model.LLMRoleToolAgent: sealed}
}

func TestLLMResolverErrorsWhenRoleHasNoUsableSystemConfig(t *testing.T) {
	resolver := NewLLMResolver(fakeLLMStore{}, LLMResolverConfig{
		Secrets: testSecrets,
	})

	if _, err := resolver.Resolve(context.Background(), "user-1", "tool_agent"); err == nil {
		t.Fatal("Resolve returned nil error, want missing role configuration error")
	}
}

func TestLLMResolverUsesPassedSystemRoleConfig(t *testing.T) {
	apiBase := "http://system.example/v1"
	modelName := "system-model"
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:        "tool_agent",
			BackendType: "llama_server",
			APIBase:     &apiBase,
			ModelName:   &modelName,
			HasAPIKey:   true,
			Enabled:     true,
			EvalStatus:  model.LLMEvalStatusPassed,
			EvalReport:  evalIdentityReport("tool_agent", "llama_server", "system.example", modelName),
		}},
		keys: sealedKeys(t, "llama_server", apiBase, "system-key"),
	}, LLMResolverConfig{
		Secrets: testSecrets,
	})

	got, err := resolver.Resolve(context.Background(), "user-1", "tool_agent")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	assertLLMConfig(t, got, LLMConfig{BaseURL: apiBase, APIKey: "system-key", Model: modelName, BackendType: "llama_server"})
}

func TestLLMResolverAllowsLocalBackendWithoutAPIKey(t *testing.T) {
	apiBase := "http://system.example/v1"
	modelName := "system-model"
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:        "tool_agent",
			BackendType: "llama_server",
			APIBase:     &apiBase,
			ModelName:   &modelName,
			Enabled:     true,
			EvalStatus:  model.LLMEvalStatusPassed,
			EvalReport:  evalIdentityReport("tool_agent", "llama_server", "system.example", modelName),
		}},
	}, LLMResolverConfig{Secrets: testSecrets})

	got, err := resolver.Resolve(context.Background(), "user-1", "tool_agent")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	assertLLMConfig(t, got, LLMConfig{BaseURL: apiBase, Model: modelName, BackendType: "llama_server"})
}

func TestLLMResolverDoesNotInheritEnvAPIKeyForDBRole(t *testing.T) {
	apiBase := "http://system.example/v1"
	modelName := "system-model"
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:        "tool_agent",
			BackendType: "llama_server",
			APIBase:     &apiBase,
			ModelName:   &modelName,
			Enabled:     true,
			EvalStatus:  model.LLMEvalStatusPassed,
			EvalReport:  evalIdentityReport("tool_agent", "llama_server", "system.example", modelName),
		}},
	}, LLMResolverConfig{
		Secrets: testSecrets,
	})

	got, err := resolver.Resolve(context.Background(), "user-1", "tool_agent")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.APIKey != "" {
		t.Fatalf("APIKey = %q, want no inherited env key", got.APIKey)
	}
}

func TestLLMResolverUsesRoleContextWindowBeforeFallback(t *testing.T) {
	apiBase := "http://system.example/v1"
	modelName := "system-model"
	contextWindow := 16000
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:          "tool_agent",
			BackendType:   "llama_server",
			APIBase:       &apiBase,
			ModelName:     &modelName,
			ContextWindow: &contextWindow,
			Enabled:       true,
			EvalStatus:    model.LLMEvalStatusPassed,
			EvalReport:    evalIdentityReportWithContext("tool_agent", "llama_server", "system.example", modelName, contextWindow),
		}},
	}, LLMResolverConfig{
		Secrets:       testSecrets,
		ContextWindow: 8000,
	})

	got, err := resolver.Resolve(context.Background(), "user-1", "tool_agent")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	assertLLMConfig(t, got, LLMConfig{BaseURL: apiBase, Model: modelName, BackendType: "llama_server", ContextWindow: contextWindow})
}

func TestLLMResolverUsesFallbackContextWindowWhenRoleUnset(t *testing.T) {
	apiBase := "http://system.example/v1"
	modelName := "system-model"
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:        "tool_agent",
			BackendType: "llama_server",
			APIBase:     &apiBase,
			ModelName:   &modelName,
			Enabled:     true,
			EvalStatus:  model.LLMEvalStatusPassed,
			EvalReport:  evalIdentityReportWithContext("tool_agent", "llama_server", "system.example", modelName, 8000),
		}},
	}, LLMResolverConfig{
		Secrets:       testSecrets,
		ContextWindow: 8000,
	})

	got, err := resolver.Resolve(context.Background(), "user-1", "tool_agent")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	assertLLMConfig(t, got, LLMConfig{BaseURL: apiBase, Model: modelName, BackendType: "llama_server", ContextWindow: 8000})
}

func TestLLMResolverAllowsEnabledRoleRegardlessOfStaleEvalIdentity(t *testing.T) {
	apiBase := "http://system.example/v1"
	modelName := "system-model"
	contextWindow := 16000
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:          "tool_agent",
			BackendType:   "llama_server",
			APIBase:       &apiBase,
			ModelName:     &modelName,
			ContextWindow: &contextWindow,
			Enabled:       true,
			EvalStatus:    model.LLMEvalStatusUntested,
		}},
	}, LLMResolverConfig{
		Secrets:       testSecrets,
		ContextWindow: 8000,
	})

	got, err := resolver.Resolve(context.Background(), "user-1", "tool_agent")
	if err != nil {
		t.Fatalf("Resolve failed for enabled untested role: %v", err)
	}
	assertLLMConfig(t, got, LLMConfig{BaseURL: apiBase, Model: modelName, BackendType: "llama_server", ContextWindow: contextWindow})
}

func TestLLMResolverAcceptsLegacyDefaultContextWindowIdentityWhenRoleContextUnset(t *testing.T) {
	apiBase := "http://system.example/v1"
	modelName := "system-model"
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:        "tool_agent",
			BackendType: "llama_server",
			APIBase:     &apiBase,
			ModelName:   &modelName,
			Enabled:     true,
			EvalStatus:  model.LLMEvalStatusPassed,
			EvalReport:  evalIdentityReport("tool_agent", "llama_server", "system.example", modelName),
		}},
	}, LLMResolverConfig{
		Secrets:       testSecrets,
		ContextWindow: 8000,
	})

	if got, err := resolver.Resolve(context.Background(), "user-1", "tool_agent"); err != nil {
		t.Fatalf("Resolve returned error for legacy eval identity with unset role context: %v", err)
	} else if got.ContextWindow != 8000 {
		t.Fatalf("ContextWindow = %d, want fallback 8000", got.ContextWindow)
	}
}

func TestLLMResolverResolvesAnthropicBackend(t *testing.T) {
	apiBase := "https://api.anthropic.com/v1"
	modelName := "claude-model"
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:        "tool_agent",
			BackendType: model.LLMBackendAnthropic,
			APIBase:     &apiBase,
			ModelName:   &modelName,
			HasAPIKey:   true,
			Enabled:     true,
			EvalStatus:  model.LLMEvalStatusUntested,
		}},
		keys: sealedKeys(t, model.LLMBackendAnthropic, apiBase, "sk-ant-secret"),
	}, LLMResolverConfig{
		Secrets:       testSecrets,
		ContextWindow: 16000,
	})

	got, err := resolver.Resolve(context.Background(), "user-1", "tool_agent")
	if err != nil {
		t.Fatalf("Resolve Anthropic: %v", err)
	}
	assertLLMConfig(t, got, LLMConfig{BaseURL: apiBase, APIKey: "sk-ant-secret", Model: modelName, BackendType: model.LLMBackendAnthropic, ContextWindow: 16000})
}

func TestLLMResolverFailsClosedWhenMarkedAPIKeyCannotBeLoaded(t *testing.T) {
	apiBase := "http://system.example/v1"
	modelName := "system-model"
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:        "tool_agent",
			BackendType: "llama_server",
			APIBase:     &apiBase,
			ModelName:   &modelName,
			HasAPIKey:   true,
			Enabled:     true,
			EvalStatus:  model.LLMEvalStatusPassed,
			EvalReport:  evalIdentityReport("tool_agent", "llama_server", "system.example", modelName),
		}},
	}, LLMResolverConfig{Secrets: testSecrets})

	if _, err := resolver.Resolve(context.Background(), "user-1", "tool_agent"); err == nil {
		t.Fatal("Resolve returned nil error, want fail-closed key retrieval error")
	}
}

func TestLLMResolverNormalizesOllamaRuntimeBaseToOpenAICompatibleV1(t *testing.T) {
	apiBase := "http://ollama:11434"
	modelName := "system-model"
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:        "tool_agent",
			BackendType: "ollama",
			APIBase:     &apiBase,
			ModelName:   &modelName,
			Enabled:     true,
			EvalStatus:  model.LLMEvalStatusPassed,
			EvalReport:  evalIdentityReport("tool_agent", "ollama", "ollama:11434", modelName),
		}},
	}, LLMResolverConfig{Secrets: testSecrets})

	got, err := resolver.Resolve(context.Background(), "user-1", "tool_agent")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.BaseURL != "http://ollama:11434/v1" {
		t.Fatalf("BaseURL = %q, want Ollama OpenAI-compatible /v1 base", got.BaseURL)
	}
}

func TestLLMResolverAllowsEnabledRoleWithFailedEvalStatus(t *testing.T) {
	apiBase := "http://system.example/v1"
	systemModel := "system-model"
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:        "tool_agent",
			BackendType: "llama_server",
			APIBase:     &apiBase,
			ModelName:   &systemModel,
			Enabled:     true,
			EvalStatus:  model.LLMEvalStatusFailed,
		}},
	}, LLMResolverConfig{Secrets: testSecrets})

	got, err := resolver.Resolve(context.Background(), "user-1", "tool_agent")
	if err != nil {
		t.Fatalf("Resolve failed for enabled role with failed eval: %v", err)
	}
	assertLLMConfig(t, got, LLMConfig{BaseURL: apiBase, Model: systemModel, BackendType: "llama_server"})
}

func TestLLMResolverAcceptsWaivedSystemRoleWithAdminReason(t *testing.T) {
	apiBase := "http://system.example/v1"
	systemModel := "system-model"
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:        "tool_agent",
			BackendType: "llama_server",
			APIBase:     &apiBase,
			ModelName:   &systemModel,
			Enabled:     true,
			EvalStatus:  model.LLMEvalStatusWaived,
			EvalReport: mergeEvalReport(evalIdentityReport("tool_agent", "llama_server", "system.example", systemModel), map[string]any{
				"admin_reason": "temporary operator waiver",
			}),
		}},
	}, LLMResolverConfig{Secrets: testSecrets})

	got, err := resolver.Resolve(context.Background(), "user-1", "tool_agent")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	assertLLMConfig(t, got, LLMConfig{BaseURL: apiBase, Model: systemModel, BackendType: "llama_server"})
}

func TestLLMResolverRejectsIncompleteBackendType(t *testing.T) {
	apiBase := "http://system.example/v1"
	systemModel := "system-model"
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:       "tool_agent",
			APIBase:    &apiBase,
			ModelName:  &systemModel,
			Enabled:    true,
			EvalStatus: model.LLMEvalStatusUntested,
		}},
	}, LLMResolverConfig{Secrets: testSecrets})

	if _, err := resolver.Resolve(context.Background(), "user-1", "tool_agent"); !errors.Is(err, ErrLLMRoleIncomplete) {
		t.Fatalf("Resolve err = %v, want ErrLLMRoleIncomplete", err)
	}
}

func TestLLMResolverUserModelOverrideRequiresEvaluatedTuple(t *testing.T) {
	apiBase := "http://system.example/v1"
	systemModel := "system-model"
	userModel := "user-model"
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:        "tool_agent",
			BackendType: "llama_server",
			APIBase:     &apiBase,
			ModelName:   &systemModel,
			Enabled:     true,
			EvalStatus:  model.LLMEvalStatusPassed,
			EvalReport: mergeEvalReport(evalIdentityReport("tool_agent", "llama_server", "system.example", systemModel), map[string]any{"model_evals": []any{
				map[string]any{"role": "tool_agent", "backend_type": "llama_server", "api_base_host": "system.example", "model_name": userModel, "status": "passed", "suite_id": model.LLMEvalSuiteID, "suite_hash": model.LLMEvalSuiteHash},
			}}),
		}},
		user: []model.LLMUserConfig{{
			UserID:    "user-1",
			Role:      "tool_agent",
			ModelName: &userModel,
		}},
	}, LLMResolverConfig{
		Secrets: testSecrets,
	})

	got, err := resolver.Resolve(context.Background(), "user-1", "tool_agent")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	assertLLMConfig(t, got, LLMConfig{BaseURL: apiBase, Model: userModel, BackendType: "llama_server"})
}

func TestLLMResolverFallsBackOnUnevaluatedUserModelOverride(t *testing.T) {
	apiBase := "http://system.example/v1"
	systemModel := "system-model"
	userModel := "user-model"
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:        "tool_agent",
			BackendType: "llama_server",
			APIBase:     &apiBase,
			ModelName:   &systemModel,
			Enabled:     true,
			EvalStatus:  model.LLMEvalStatusPassed,
			EvalReport:  mergeEvalReport(evalIdentityReport("tool_agent", "llama_server", "system.example", systemModel), map[string]any{"model_evals": []any{}}),
		}},
		user: []model.LLMUserConfig{{
			UserID:    "user-1",
			Role:      "tool_agent",
			ModelName: &userModel,
		}},
	}, LLMResolverConfig{Secrets: testSecrets})

	got, err := resolver.Resolve(context.Background(), "user-1", "tool_agent")
	if err != nil {
		t.Fatalf("Resolve err = %v, want graceful fallback to system default", err)
	}
	assertLLMConfig(t, got, LLMConfig{BaseURL: apiBase, Model: systemModel, BackendType: "llama_server"})
}

// A key is not sent to an address that was changed without entering it again.
func TestLLMResolverErrorsWhenAPIKeyWasStoredForAnotherAddress(t *testing.T) {
	apiBase := "http://system.example/v1"
	modelName := "system-model"
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role: "tool_agent", BackendType: "llama_server", APIBase: &apiBase, ModelName: &modelName, HasAPIKey: true, Enabled: true,
			EvalStatus: model.LLMEvalStatusPassed, EvalReport: evalIdentityReport("tool_agent", "llama_server", "system.example", modelName),
		}},
		keys: sealedKeys(t, "llama_server", "http://other.example/v1", "system-key"),
	}, LLMResolverConfig{Secrets: testSecrets})

	if _, err := resolver.Resolve(t.Context(), "user-1", "tool_agent"); !errors.Is(err, secretstore.ErrUnreadable) {
		t.Fatalf("got %v", err)
	}
}

func TestLLMResolverErrorsWhenEncryptedSystemKeyNeedsMissingEncryptionKey(t *testing.T) {
	apiBase := "http://system.example/v1"
	systemModel := "system-model"
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:        "tool_agent",
			BackendType: "llama_server",
			APIBase:     &apiBase,
			ModelName:   &systemModel,
			HasAPIKey:   true,
			Enabled:     true,
			EvalStatus:  model.LLMEvalStatusPassed,
			EvalReport:  evalIdentityReport("tool_agent", "llama_server", "system.example", systemModel),
		}},
		keys: sealedKeys(t, "llama_server", apiBase, "system-key"),
	}, LLMResolverConfig{})

	if _, err := resolver.Resolve(context.Background(), "user-1", "tool_agent"); err == nil {
		t.Fatal("Resolve returned nil error, want decrypt error")
	}
}

func TestLLMResolverFallsBackToSystemDefaultOnUnevaluatedUserOverride(t *testing.T) {
	apiBase := "http://system.example/v1"
	systemModel := "system-model"
	overrideModel := "other-model"
	resolver := NewLLMResolver(fakeLLMStore{
		system: []model.LLMSystemConfig{{
			Role:        "tool_agent",
			BackendType: "llama_server",
			APIBase:     &apiBase,
			ModelName:   &systemModel,
			Enabled:     true,
			EvalStatus:  model.LLMEvalStatusUntested,
		}},
		user: []model.LLMUserConfig{{
			UserID:    "user-1",
			Role:      "tool_agent",
			ModelName: &overrideModel,
		}},
	}, LLMResolverConfig{Secrets: testSecrets})

	got, err := resolver.Resolve(context.Background(), "user-1", "tool_agent")
	if err != nil {
		t.Fatalf("Resolve err = %v, want graceful fallback to system default", err)
	}
	if got.Model != systemModel {
		t.Fatalf("resolved model = %q, want system default %q", got.Model, systemModel)
	}
}

func TestLLMResolverRejectsLiteralDefaultRole(t *testing.T) {
	resolver := NewLLMResolver(fakeLLMStore{}, LLMResolverConfig{Secrets: testSecrets})

	if _, err := resolver.Resolve(context.Background(), "user-1", "default"); err == nil {
		t.Fatal("Resolve accepted legacy default role")
	}
}

func assertLLMConfig(t *testing.T, got, want LLMConfig) {
	t.Helper()
	if got != want {
		t.Fatalf("LLMConfig = %+v, want %+v", got, want)
	}
}

func evalIdentityReport(role, backendType, host, modelName string) map[string]any {
	return map[string]any{"identity": map[string]any{
		"role":          role,
		"backend_type":  backendType,
		"api_base_host": host,
		"model_name":    modelName,
		"suite_id":      model.LLMEvalSuiteID,
		"suite_hash":    model.LLMEvalSuiteHash,
	}}
}

func evalIdentityReportWithContext(role, backendType, host, modelName string, contextWindow int) map[string]any {
	report := evalIdentityReport(role, backendType, host, modelName)
	report["identity"].(map[string]any)["context_window"] = contextWindow
	return report
}

func mergeEvalReport(base map[string]any, extra map[string]any) map[string]any {
	maps.Copy(base, extra)
	return base
}

type fakeLLMStore struct {
	system []model.LLMSystemConfig
	user   []model.LLMUserConfig
	keys   map[string]string
	err    error
}

func (s fakeLLMStore) GetLLMRole(_ context.Context, role string) (model.LLMSystemConfig, string, error) {
	for _, cfg := range s.system {
		if cfg.Role == role {
			return cfg, s.keys[role], s.err
		}
	}
	return model.LLMSystemConfig{}, "", s.err
}

func (s fakeLLMStore) GetLLMUserConfig(_ context.Context, userID string) ([]model.LLMUserConfig, error) {
	var configs []model.LLMUserConfig
	for _, cfg := range s.user {
		if cfg.UserID == userID {
			configs = append(configs, cfg)
		}
	}
	return configs, s.err
}

func TestLLMResolverKeepsEffortAndSeparatesUserOverrides(t *testing.T) {
	base, primary, effort := "https://llm.example/v1", "primary", "medium"
	first, second := "first", "second"
	approved := func(name string) map[string]any {
		report := evalIdentityReport(model.LLMRoleToolAgent, model.LLMBackendOpenAI, "llm.example", name)
		report["identity"].(map[string]any)["reasoning_effort"] = effort
		report["status"] = model.LLMEvalStatusPassed
		return report
	}
	cfg := model.LLMSystemConfig{
		Role: model.LLMRoleToolAgent, BackendType: model.LLMBackendOpenAI,
		APIBase: &base, ModelName: &primary, Enabled: true, ReasoningEffort: &effort,
		EvalReport: map[string]any{"model_evals": []any{approved(first), approved(second)}},
	}
	store := fakeLLMStore{
		system: []model.LLMSystemConfig{cfg},
		user: []model.LLMUserConfig{
			{UserID: "one", Role: cfg.Role, ModelName: &first},
			{UserID: "two", Role: cfg.Role, ModelName: &second},
		},
	}
	resolver := NewLLMResolver(store, LLMResolverConfig{ContextWindow: 8000})
	check := func(userID, want string) {
		t.Helper()
		got, err := resolver.Resolve(t.Context(), userID, cfg.Role)
		if err != nil || got.Model != want || got.ReasoningEffort != effort {
			t.Fatalf("user %q: model=%q effort=%q err=%v, want %q and %q", userID, got.Model, got.ReasoningEffort, err, want, effort)
		}
	}
	check("one", first)
	check("two", second)
	check("unconfigured", primary)
	check("one", first)
	failed := approved(first)
	failed["status"] = model.LLMEvalStatusFailed
	failed["identity"].(map[string]any)["context_window"] = 8000
	cfg.EvalReport["model_evals"] = append(cfg.EvalReport["model_evals"].([]any), failed)
	check("one", primary)
	check("two", second)
}
