package agent

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestDefaultProfilesExposeAgentPresets(t *testing.T) {
	// 14 serialized JSON fields + 1 internal HasContextTokenOverride flag.
	if fields := reflect.TypeOf(ModelProfile{}).NumField(); fields != 15 {
		t.Fatalf("ModelProfile field count = %d, want 15", fields)
	}

	tests := map[string]ModelProfile{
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

	for name, want := range tests {
		t.Run(name, func(t *testing.T) {
			got := GetProfile(name, "", nil)
			assertProfile(t, got, want)
		})
	}

	// Verify monotonicity across tiny <= small <= medium <= large.
	order := []string{"tiny", "small", "medium", "large"}
	for i := 1; i < len(order); i++ {
		prev := GetProfile(order[i-1], "", nil)
		curr := GetProfile(order[i], "", nil)
		if curr.MaxTools < prev.MaxTools ||
			curr.MaxToolsPerTurn < prev.MaxToolsPerTurn ||
			curr.ToolResultLimit < prev.ToolResultLimit ||
			curr.MaxContextTokens < prev.MaxContextTokens ||
			curr.HistoryMessages < prev.HistoryMessages ||
			curr.Temperature < prev.Temperature ||
			curr.TopP < prev.TopP ||
			curr.PresencePenalty < prev.PresencePenalty ||
			curr.MaxResponseTokens < prev.MaxResponseTokens {
			t.Fatalf("non-monotonic presets between %s (%+v) and %s (%+v)", order[i-1], prev, order[i], curr)
		}
	}
}

func TestDetectModelSizeRules(t *testing.T) {
	tests := map[string]string{
		"claude-3-5-sonnet":           "large",
		"gpt-4o-mini":                 "large",
		"gpt-5":                       "large",
		"o3-mini":                     "large",
		"openai/o4-mini":              "large",
		"gemini-1.5-pro":              "large",
		"gemini-4-hydrogen":           "large",
		"command-r":                   "large",
		"deepseek-chat":               "large",
		"deepseek-reasoner":           "large",
		"deepseek-v3":                 "large",
		"deepseek-r1":                 "large",
		"mistral-large":               "large",
		"grok-3":                      "large",
		"local mini":                  "tiny",
		"llama-3.2-3b":                "tiny",
		"qwen2.5-1.5b":                "tiny",
		"phi-3.8b":                    "tiny",
		"qwen3.5-9b":                  "small",
		"deepseek-r1-distill-qwen-7b": "small",
		"gpt4all-7b":                  "small",
		"command-r7b":                 "small",
		"mistral-22b":                 "medium",
		"qwen3:30b-a3b":               "medium",
		"deepseek-r1-70b":             "large",
		"llama_3_70b":                 "large",
		"llama70b":                    "large",
		"mixtral:8x7b":                "large",
		"no-size-local-model":         "small",
	}

	for modelName, want := range tests {
		t.Run(modelName, func(t *testing.T) {
			if got := DetectModelSize(modelName); got != want {
				t.Fatalf("DetectModelSize(%q) = %q, want %q", modelName, got, want)
			}
		})
	}
}

func TestGetProfileContextTokenOverrideFlag(t *testing.T) {
	pDefault := GetProfile("small", "", nil)
	if pDefault.HasContextTokenOverride {
		t.Fatal("default preset should not set HasContextTokenOverride")
	}

	pNil := GetProfile("custom", "mistral-22b", map[string]any{"max_context_tokens": nil})
	if pNil.HasContextTokenOverride || pNil.MaxContextTokens != defaultProfiles["medium"].MaxContextTokens {
		t.Fatalf("nil override = %+v, want HasContextTokenOverride=false and medium fallback", pNil)
	}

	pZero := GetProfile("custom", "mistral-22b", map[string]any{"max_context_tokens": 0})
	if pZero.HasContextTokenOverride {
		t.Fatal("zero override should not set HasContextTokenOverride")
	}

	pExplicit := GetProfile("custom", "mistral-22b", map[string]any{"max_context_tokens": 16384})
	if !pExplicit.HasContextTokenOverride || pExplicit.MaxContextTokens != 16384 {
		t.Fatalf("explicit override = %+v, want HasContextTokenOverride=true and 16384", pExplicit)
	}
}

func TestLoadProfileWithModelResolvesAuto(t *testing.T) {
	got, err := LoadProfileWithModel(context.Background(), fakeProfileStore{}, "user-1", "auto", "mistral-22b")
	if err != nil {
		t.Fatalf("LoadProfileWithModel: %v", err)
	}
	assertProfile(t, *got, GetProfile("medium", "", nil))
}

func TestGetProfileAutoDetectionAndOverrides(t *testing.T) {
	got := GetProfile("auto", "mistral-22b", map[string]any{
		"max_tools":            3,
		"use_router":           false,
		"temperature":          0.15,
		"system_prompt_mode":   "compact",
		"unknown_future_field": "ignored",
	})

	want := GetProfile("medium", "", nil)
	want.MaxTools = 3
	want.UseRouter = false
	want.Temperature = 0.15
	want.SystemPromptMode = "compact"
	assertProfile(t, got, want)
}

func TestLoadProfileAppliesStoredBaseAndOverrides(t *testing.T) {
	store := fakeProfileStore{value: []byte(`{
		"enabled": true,
		"base_profile": "large",
		"overrides": {
			"max_tools": 8,
			"use_router": true,
			"temperature": 0.25,
			"history_messages": 7
		}
	}`)}

	got, err := LoadProfile(context.Background(), store, "user-1", "small")
	if err != nil {
		t.Fatalf("LoadProfile: %v", err)
	}

	want := GetProfile("large", "", nil)
	want.MaxTools = 8
	want.UseRouter = true
	want.Temperature = 0.25
	want.HistoryMessages = 7
	assertProfile(t, *got, want)
}

func TestLoadProfileEnforcesStoredDisabledFlag(t *testing.T) {
	store := fakeProfileStore{value: []byte(`{
		"enabled": false,
		"base_profile": "large"
	}`)}

	got, err := LoadProfile(context.Background(), store, "user-1", "small")
	if err != nil {
		t.Fatalf("LoadProfile: %v", err)
	}

	if got.Enabled {
		t.Fatal("LoadProfile ignored enabled=false")
	}
	want := GetProfile("large", "", nil)
	want.Enabled = false
	assertProfile(t, *got, want)
}

func TestLoadProfileFallsBackOnStoreErrorAndMalformedJSON(t *testing.T) {
	t.Run("store error", func(t *testing.T) {
		got, err := LoadProfile(context.Background(), fakeProfileStore{err: errors.New("db unavailable")}, "user-1", "tiny")
		if err != nil {
			t.Fatalf("LoadProfile: %v", err)
		}
		assertProfile(t, *got, GetProfile("tiny", "", nil))
	})

	t.Run("malformed json", func(t *testing.T) {
		got, err := LoadProfile(context.Background(), fakeProfileStore{value: []byte(`{"base_profile":`)}, "user-1", "large")
		if err != nil {
			t.Fatalf("LoadProfile: %v", err)
		}
		assertProfile(t, *got, GetProfile("large", "", nil))
	})
}

func assertProfile(t *testing.T, got, want ModelProfile) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("profile = %+v, want %+v", got, want)
	}
}

type fakeProfileStore struct {
	value []byte
	err   error
}

func (s fakeProfileStore) GetMLUserSetting(ctx context.Context, userID, key string) ([]byte, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.value, nil
}
