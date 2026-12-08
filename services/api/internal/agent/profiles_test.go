package agent

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestDefaultProfilesExposeAgentPresets(t *testing.T) {
	// 17 serialized JSON fields + 1 internal HasContextTokenOverride flag.
	if fields := reflect.TypeOf(ModelProfile{}).NumField(); fields != 18 {
		t.Fatalf("ModelProfile field count = %d, want 18", fields)
	}

	tests := map[string]ModelProfile{
		"tiny": {
			Enabled: true, MaxTools: 4, UseRouter: true, ToolExposure: "auto", MaxToolsPerTurn: 1, ToolResultLimit: 5,
			EnableSQLAgent: false, FewShotCount: 3, SystemPromptMode: "compact",
			MaxContextTokens: 4096, HistoryMessages: 5,
			Temperature: 0.2, TopP: 0.8, PresencePenalty: 0.3, MaxResponseTokens: 1000,
			MaxHops: 5, ReplayTurns: 0,
		},
		"small": {
			Enabled: true, MaxTools: 6, UseRouter: true, ToolExposure: "auto", MaxToolsPerTurn: 3, ToolResultLimit: 12,
			EnableSQLAgent: true, FewShotCount: 3, SystemPromptMode: "compact",
			MaxContextTokens: 12000, HistoryMessages: 10,
			Temperature: 0.3, TopP: 0.9, PresencePenalty: 0.3, MaxResponseTokens: 3000,
			MaxHops: 6, ReplayTurns: 1,
		},
		"medium": {
			Enabled: true, MaxTools: 10, UseRouter: true, ToolExposure: "auto", MaxToolsPerTurn: 4, ToolResultLimit: 15,
			EnableSQLAgent: true, FewShotCount: 2, SystemPromptMode: "standard",
			MaxContextTokens: 32000, HistoryMessages: 20,
			Temperature: 0.5, TopP: 0.9, PresencePenalty: 0.4, MaxResponseTokens: 6000,
			MaxHops: 8, ReplayTurns: 2,
		},
		"large": {
			Enabled: true, MaxTools: 20, UseRouter: false, ToolExposure: "auto", MaxToolsPerTurn: 5, ToolResultLimit: 50,
			EnableSQLAgent: true, FewShotCount: 0, SystemPromptMode: "rich",
			MaxContextTokens: 128000, HistoryMessages: 30,
			Temperature: 0.7, TopP: 0.95, PresencePenalty: 0.5, MaxResponseTokens: 12000,
			MaxHops: 12, ReplayTurns: 4,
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
			curr.MaxResponseTokens < prev.MaxResponseTokens ||
			curr.MaxHops < prev.MaxHops ||
			curr.ReplayTurns < prev.ReplayTurns {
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
	// A stored use_router=false without tool_exposure maps to full.
	want.ToolExposure = ToolExposureFull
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

func TestResolveProfileTwoAxes(t *testing.T) {
	tests := []struct {
		name string
		req  ProfileRequest
		want ProfileResolution
		// check replaces the default per-axis field check when overrides apply.
		check func(t *testing.T, p ModelProfile)
	}{
		{
			name: "large name, small window",
			req:  ProfileRequest{BaseProfile: "auto", ModelName: "gemini-2.5-flash", ContextWindow: 8000},
			want: ProfileResolution{
				BudgetProfile: "small", BudgetResolvedFrom: ProfileSourceContextWindow,
				CapabilityProfile: "large", CapabilityResolvedFrom: ProfileSourceModelName,
			},
		},
		{
			name: "small name, large window",
			req:  ProfileRequest{BaseProfile: "auto", ModelName: "qwen3-8b", ContextWindow: 131072},
			want: ProfileResolution{
				BudgetProfile: "large", BudgetResolvedFrom: ProfileSourceContextWindow,
				CapabilityProfile: "small", CapabilityResolvedFrom: ProfileSourceModelName,
			},
		},
		{
			name: "unknown name without window",
			req:  ProfileRequest{BaseProfile: "auto", ModelName: "no-size-local-model"},
			want: ProfileResolution{
				BudgetProfile: "small", BudgetResolvedFrom: ProfileSourceModelName,
				CapabilityProfile: "small", CapabilityResolvedFrom: ProfileSourceModelName,
			},
		},
		{
			name: "no name without window",
			req:  ProfileRequest{BaseProfile: "auto"},
			want: ProfileResolution{
				BudgetProfile: "small", BudgetResolvedFrom: ProfileSourceModelName,
				CapabilityProfile: "small", CapabilityResolvedFrom: ProfileSourceModelName,
			},
		},
		{
			name: "large name without window follows model class",
			req:  ProfileRequest{BaseProfile: "auto", ModelName: "claude-3-5-sonnet"},
			want: ProfileResolution{
				BudgetProfile: "large", BudgetResolvedFrom: ProfileSourceModelName,
				CapabilityProfile: "large", CapabilityResolvedFrom: ProfileSourceModelName,
			},
		},
		{
			name: "explicit preset applies to both axes",
			req:  ProfileRequest{BaseProfile: "large", ModelName: "qwen3-8b", ContextWindow: 4096},
			want: ProfileResolution{
				BudgetProfile: "large", BudgetResolvedFrom: ProfileSourceUserOverride,
				CapabilityProfile: "large", CapabilityResolvedFrom: ProfileSourceUserOverride,
			},
		},
		{
			name: "explicit preset ignores capability choice",
			req:  ProfileRequest{BaseProfile: "tiny", CapabilityProfile: "large", ModelName: "qwen3-8b", ContextWindow: 131072},
			want: ProfileResolution{
				BudgetProfile: "tiny", BudgetResolvedFrom: ProfileSourceUserOverride,
				CapabilityProfile: "tiny", CapabilityResolvedFrom: ProfileSourceUserOverride,
			},
		},
		{
			name: "capability choice under auto",
			req:  ProfileRequest{BaseProfile: "auto", CapabilityProfile: "medium", ModelName: "qwen3-8b", ContextWindow: 8000},
			want: ProfileResolution{
				BudgetProfile: "small", BudgetResolvedFrom: ProfileSourceContextWindow,
				CapabilityProfile: "medium", CapabilityResolvedFrom: ProfileSourceUserOverride,
			},
		},
		{
			name: "capability choice without window drives budget",
			req:  ProfileRequest{BaseProfile: "custom", CapabilityProfile: "medium", ModelName: "qwen3-8b"},
			want: ProfileResolution{
				BudgetProfile: "medium", BudgetResolvedFrom: ProfileSourceUserOverride,
				CapabilityProfile: "medium", CapabilityResolvedFrom: ProfileSourceUserOverride,
			},
		},
		{
			name: "invalid capability choice falls back to model name",
			req:  ProfileRequest{BaseProfile: "auto", CapabilityProfile: "ultra", ModelName: "mistral-22b", ContextWindow: 64000},
			want: ProfileResolution{
				BudgetProfile: "large", BudgetResolvedFrom: ProfileSourceContextWindow,
				CapabilityProfile: "medium", CapabilityResolvedFrom: ProfileSourceModelName,
			},
		},
		{
			name: "custom with overrides",
			req: ProfileRequest{
				BaseProfile: "custom", ModelName: "gemini-2.5-flash", ContextWindow: 32768,
				Overrides: map[string]any{"max_tools": 3, "temperature": 0.1, "max_hops": 9},
			},
			want: ProfileResolution{
				BudgetProfile: "medium", BudgetResolvedFrom: ProfileSourceContextWindow,
				CapabilityProfile: "large", CapabilityResolvedFrom: ProfileSourceModelName,
			},
			check: func(t *testing.T, p ModelProfile) {
				if p.MaxTools != 3 || p.Temperature != 0.1 || p.MaxHops != 9 {
					t.Fatalf("overrides not applied: %+v", p)
				}
				if p.HistoryMessages != defaultProfiles["medium"].HistoryMessages || p.SystemPromptMode != "rich" {
					t.Fatalf("non-overridden fields not from their axes: %+v", p)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, resolution := ResolveProfile(tc.req)
			if resolution != tc.want {
				t.Fatalf("resolution = %+v, want %+v", resolution, tc.want)
			}
			if tc.check != nil {
				tc.check(t, got)
				return
			}
			budget := defaultProfiles[tc.want.BudgetProfile]
			capability := defaultProfiles[tc.want.CapabilityProfile]
			if got.MaxTools != budget.MaxTools || got.HistoryMessages != budget.HistoryMessages || got.ReplayTurns != budget.ReplayTurns {
				t.Fatalf("budget fields = max_tools %d history %d replay %d, want %s preset", got.MaxTools, got.HistoryMessages, got.ReplayTurns, tc.want.BudgetProfile)
			}
			if got.SystemPromptMode != capability.SystemPromptMode || got.MaxHops != capability.MaxHops || got.Temperature != capability.Temperature {
				t.Fatalf("capability fields = mode %q hops %d temperature %g, want %s preset", got.SystemPromptMode, got.MaxHops, got.Temperature, tc.want.CapabilityProfile)
			}
			if got.ToolExposure != ToolExposureAuto {
				t.Fatalf("tool_exposure = %q, want auto", got.ToolExposure)
			}
		})
	}
}

func TestBudgetProfileWindowThresholds(t *testing.T) {
	tests := map[int]string{
		1024: "tiny", 5999: "tiny", 6000: "small", 15999: "small",
		16000: "medium", 63999: "medium", 64000: "large", 2000000: "large",
	}
	for window, want := range tests {
		if got := budgetProfileForWindow(window); got != want {
			t.Fatalf("budgetProfileForWindow(%d) = %q, want %q", window, got, want)
		}
	}
}

// TestMixProfileAxesAssignsEveryField pins which preset each field comes
// from. tiny and large differ in every axis field, so a field missing from
// mixProfileAxes or assigned to the wrong axis fails here.
func TestMixProfileAxesAssignsEveryField(t *testing.T) {
	budgetFields := map[string]bool{
		"max_tools": true, "history_messages": true, "tool_result_limit": true, "max_response_tokens": true,
		"max_context_tokens": true, "replay_turns": true, "use_router": true,
	}
	capabilityFields := map[string]bool{
		"temperature": true, "top_p": true, "presence_penalty": true, "few_shot_count": true,
		"system_prompt_mode": true, "max_tools_per_turn": true, "enable_sql_agent": true, "max_hops": true,
	}
	axisFree := map[string]bool{"enabled": true, "tool_exposure": true, "-": true}

	budget, capability := defaultProfiles["large"], defaultProfiles["tiny"]
	mixed := mixProfileAxes(budget, capability)
	typ := reflect.TypeOf(mixed)
	for i := range typ.NumField() {
		field := typ.Field(i)
		tag := field.Tag.Get("json")
		got := reflect.ValueOf(mixed).Field(i).Interface()
		switch {
		case budgetFields[tag]:
			if want := reflect.ValueOf(budget).Field(i).Interface(); got != want {
				t.Errorf("%s = %v, want budget value %v", tag, got, want)
			}
			if got == reflect.ValueOf(capability).Field(i).Interface() {
				t.Errorf("%s: tiny and large share a value; the test cannot tell the axes apart", tag)
			}
		case capabilityFields[tag]:
			if want := reflect.ValueOf(capability).Field(i).Interface(); got != want {
				t.Errorf("%s = %v, want capability value %v", tag, got, want)
			}
			if got == reflect.ValueOf(budget).Field(i).Interface() {
				t.Errorf("%s: tiny and large share a value; the test cannot tell the axes apart", tag)
			}
		case axisFree[tag]:
		default:
			t.Errorf("field %s (%s) is assigned to no axis", field.Name, tag)
		}
	}
}

func TestStoredCustomProfileToolExposureMapping(t *testing.T) {
	tests := []struct {
		name          string
		overrides     string
		wantExposure  string
		wantUseRouter bool
	}{
		{"use_router false maps to full", `{"use_router": false}`, ToolExposureFull, false},
		{"use_router true maps to auto", `{"use_router": true}`, ToolExposureAuto, true},
		{"tool_exposure wins over use_router", `{"use_router": false, "tool_exposure": "index"}`, ToolExposureIndex, true},
		{"explicit auto wins over use_router", `{"use_router": false, "tool_exposure": "auto"}`, ToolExposureAuto, true},
		{"tool_exposure full alone", `{"tool_exposure": "full"}`, ToolExposureFull, false},
		{"tool_exposure domains alone", `{"tool_exposure": "domains"}`, ToolExposureDomains, true},
		{"invalid tool_exposure falls back to use_router", `{"use_router": false, "tool_exposure": "everything"}`, ToolExposureFull, false},
		{"max_tools never changes the mode", `{"max_tools": 30}`, ToolExposureAuto, true},
		{"max_tools with use_router keeps the mapping", `{"max_tools": 1, "use_router": true}`, ToolExposureAuto, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := fakeProfileStore{value: []byte(`{"enabled": true, "base_profile": "custom", "overrides": ` + tc.overrides + `}`)}
			setting, ok := loadUserProfileSetting(context.Background(), store, "user-1")
			if !ok {
				t.Fatal("stored setting not loaded")
			}
			got, _ := resolveProfileFromSetting(setting, ok, "auto", "qwen3-8b", 8000)
			if got.ToolExposure != tc.wantExposure || got.UseRouter != tc.wantUseRouter {
				t.Fatalf("tool_exposure=%q use_router=%v, want %q %v", got.ToolExposure, got.UseRouter, tc.wantExposure, tc.wantUseRouter)
			}
		})
	}
}

func TestProfileOverridesMaxHopsAndReplayTurns(t *testing.T) {
	small := defaultProfiles["small"]
	for _, tc := range []struct {
		value any
		want  int
	}{
		{2, 2}, {16, 16}, {9.0, 9}, {1, small.MaxHops}, {17, small.MaxHops}, {"8", small.MaxHops}, {7.5, small.MaxHops},
	} {
		got := GetProfile("small", "", map[string]any{"max_hops": tc.value})
		if got.MaxHops != tc.want {
			t.Fatalf("max_hops override %v = %d, want %d", tc.value, got.MaxHops, tc.want)
		}
	}
	if got := GetProfile("small", "", map[string]any{"replay_turns": 4}); got.ReplayTurns != small.ReplayTurns {
		t.Fatalf("replay_turns override applied: %d, want %d", got.ReplayTurns, small.ReplayTurns)
	}
}

func TestResolveProfileFromSettingUsesContextWindowAndCapabilityChoice(t *testing.T) {
	store := fakeProfileStore{value: []byte(`{"enabled": true, "base_profile": "auto", "capability_profile": "medium"}`)}
	setting, ok := loadUserProfileSetting(context.Background(), store, "user-1")
	if !ok {
		t.Fatal("stored setting not loaded")
	}
	got, resolution := resolveProfileFromSetting(setting, ok, "auto", "gemini-2.5-flash", 8000)
	want := ProfileResolution{
		BudgetProfile: "small", BudgetResolvedFrom: ProfileSourceContextWindow,
		CapabilityProfile: "medium", CapabilityResolvedFrom: ProfileSourceUserOverride,
	}
	if resolution != want {
		t.Fatalf("resolution = %+v, want %+v", resolution, want)
	}
	if got.MaxTools != defaultProfiles["small"].MaxTools || got.SystemPromptMode != defaultProfiles["medium"].SystemPromptMode {
		t.Fatalf("profile = %+v, want small budget and medium capability", got)
	}

	// Without a stored setting the default profile resolves both axes.
	_, resolution = resolveProfileFromSetting(userProfileSetting{}, false, "auto", "qwen3-8b", 131072)
	if resolution.BudgetProfile != "large" || resolution.CapabilityProfile != "small" {
		t.Fatalf("resolution without setting = %+v, want large budget and small capability", resolution)
	}
}

func TestResolveChatProfileDefaults(t *testing.T) {
	t.Run("custom with capability choice", func(t *testing.T) {
		store := fakeProfileStore{value: []byte(`{"enabled": true, "base_profile": "custom", "capability_profile": "medium", "overrides": {"max_tools": 4}}`)}
		got := ResolveChatProfileDefaults(context.Background(), store, "user-1", "auto", "gemini-2.5-flash", 8000)
		if got.DefaultProfile != "auto" || got.AutoResolvedProfile != "large" || got.AutoBudgetProfile != "small" {
			t.Fatalf("auto fields = %+v", got)
		}
		if got.BudgetProfile != "small" || got.BudgetResolvedFrom != ProfileSourceContextWindow ||
			got.CapabilityProfile != "medium" || got.CapabilityResolvedFrom != ProfileSourceUserOverride {
			t.Fatalf("axes = %+v", got)
		}
		if len(got.Presets) != 4 {
			t.Fatalf("presets = %d, want 4", len(got.Presets))
		}
	})

	t.Run("explicit preset", func(t *testing.T) {
		store := fakeProfileStore{value: []byte(`{"enabled": true, "base_profile": "large"}`)}
		got := ResolveChatProfileDefaults(context.Background(), store, "user-1", "auto", "qwen3-8b", 8000)
		if got.AutoResolvedProfile != "small" || got.AutoBudgetProfile != "small" ||
			got.BudgetProfile != "large" || got.BudgetResolvedFrom != ProfileSourceUserOverride ||
			got.CapabilityProfile != "large" || got.CapabilityResolvedFrom != ProfileSourceUserOverride {
			t.Fatalf("defaults = %+v", got)
		}
	})

	t.Run("no stored setting", func(t *testing.T) {
		got := ResolveChatProfileDefaults(context.Background(), fakeProfileStore{err: errors.New("no rows")}, "user-1", "auto", "qwen3-8b", 131072)
		if got.AutoBudgetProfile != "large" || got.BudgetProfile != "large" || got.BudgetResolvedFrom != ProfileSourceContextWindow ||
			got.CapabilityProfile != "small" || got.CapabilityResolvedFrom != ProfileSourceModelName {
			t.Fatalf("defaults = %+v", got)
		}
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
