package automation

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func setRulesEnginePauseProbeForTest(probe func(context.Context, *database.DB) (bool, error)) func() {
	previous := rulesEnginePauseProbe
	rulesEnginePauseProbe = probe
	return func() {
		rulesEnginePauseProbe = previous
	}
}

func TestShouldEvaluateRule(t *testing.T) {
	tests := []struct {
		name         string
		rule         model.AutomationRule
		triggerEvent string
		want         bool
	}{
		{
			"active on_import matches on_import",
			model.AutomationRule{IsActive: true, TriggerEvent: "on_import"},
			"on_import", true,
		},
		{
			"active on_enrichment skipped by on_import filter",
			model.AutomationRule{IsActive: true, TriggerEvent: "on_enrichment_complete"},
			"on_import", false,
		},
		{
			"empty trigger never matches",
			model.AutomationRule{IsActive: true, TriggerEvent: "on_enrichment_complete"},
			"", false,
		},
		{
			"inactive rule always skipped",
			model.AutomationRule{IsActive: false, TriggerEvent: "on_import"},
			"on_import", false,
		},
		{
			"electric_sync always skipped",
			model.AutomationRule{IsActive: true, TriggerEvent: "on_import", SystemType: new("electric_sync")},
			"on_import", false,
		},
		{
			"indoor_sync always skipped",
			model.AutomationRule{IsActive: true, TriggerEvent: "on_import", SystemType: new("indoor_sync")},
			"", false,
		},
		{
			"round_trip system rule NOT skipped",
			model.AutomationRule{IsActive: true, TriggerEvent: "on_import", SystemType: new("round_trip")},
			"on_import", true,
		},
		{
			"removed commute_sync system rule no longer special-cased",
			model.AutomationRule{IsActive: true, TriggerEvent: "on_import", SystemType: new("commute_sync")},
			"on_import", true,
		},
		{
			"frost system rule NOT skipped",
			model.AutomationRule{IsActive: true, TriggerEvent: "on_import", SystemType: new("frost")},
			"on_import", true,
		},
		{
			"on_manual_apply skips import",
			model.AutomationRule{IsActive: true, TriggerEvent: "on_manual_apply"},
			"on_import", false,
		},
		{
			"on_manual_apply matches manual trigger",
			model.AutomationRule{IsActive: true, TriggerEvent: "on_manual_apply"},
			"on_manual_apply", true,
		},
		// Phase 4b.B.5.1 — lift_detected uses on_enrichment_complete; it must
		// fire when the lift candidate handlers re-run rules with that trigger
		// and stay quiet when an on_import sweep runs.
		{
			"lift_detected fires on_enrichment_complete",
			model.AutomationRule{IsActive: true, TriggerEvent: "on_enrichment_complete", SystemType: new("lift_detected")},
			"on_enrichment_complete", true,
		},
		{
			"lift_detected does NOT fire on_import",
			model.AutomationRule{IsActive: true, TriggerEvent: "on_enrichment_complete", SystemType: new("lift_detected")},
			"on_import", false,
		},
	}
	for _, tc := range []struct {
		event, trigger string
		want           bool
	}{
		{"backfill", "on_manual_apply", false}, {"recompute", "on_manual_apply", false},
		{"recompute", "on_import", true}, {"backfill", "on_enrichment_complete", true},
		{"manual", "on_manual_apply", true}, {"manual", "on_import", true}, {"manual", "on_enrichment_complete", true},
		{"manual", "on_gear_usage_update", false}, {"on_gear_usage_update", "on_gear_usage_update", false},
	} {
		if got := shouldEvaluateRule(model.AutomationRule{IsActive: true, TriggerEvent: tc.trigger}, tc.event); got != tc.want {
			t.Errorf("%s with %s = %v", tc.event, tc.trigger, got)
		}
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldEvaluateRule(tt.rule, tt.triggerEvent); got != tt.want {
				t.Errorf("shouldEvaluateRule() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSystemRuleRetractionDefaultCoversBooleanRuleFields(t *testing.T) {
	for _, field := range []string{
		"is_round_trip",
		"is_indoor",
		"is_electric",
		"is_virtual",
		"is_commute",
		"exclude_from_stats",
		"exclude_from_heatmap",
		"hide_map",
	} {
		got, ok := systemRuleRetractionDefault(field)
		if !ok {
			t.Fatalf("systemRuleRetractionDefault(%q) missing", field)
		}
		if got != false {
			t.Fatalf("systemRuleRetractionDefault(%q) = %#v, want false", field, got)
		}
	}

	if _, ok := systemRuleRetractionDefault("title"); ok {
		t.Fatal("systemRuleRetractionDefault(\"title\") must not retract arbitrary fields")
	}
}

func TestApplyRulesToActivityReturnsPausedBeforeActivityRead(t *testing.T) {
	restore := setRulesEnginePauseProbeForTest(func(context.Context, *database.DB) (bool, error) {
		return true, nil
	})
	defer restore()

	_, err := ApplyRulesToActivity(context.Background(), nil, "activity-id", "user-id", nil, "on_import")
	if !errors.Is(err, ErrRulesEnginePaused) {
		t.Fatalf("ApplyRulesToActivity error = %v, want ErrRulesEnginePaused", err)
	}
}

func TestApplyRulesToActivityReturnsPausedWhenAdvisoryLockHeld(t *testing.T) {
	dsn := testdb.RequireSafeDSN(t)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(func() { pool.Close() })

	lockConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire lock connection: %v", err)
	}
	defer lockConn.Release()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock($1, $2)`, rulesEnginePauseLockNamespace, rulesEnginePauseLockKey); err != nil {
		t.Fatalf("take advisory lock: %v", err)
	}
	defer func() {
		if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_unlock($1, $2)`, rulesEnginePauseLockNamespace, rulesEnginePauseLockKey); err != nil {
			t.Errorf("release advisory lock: %v", err)
		}
	}()

	_, err = ApplyRulesToActivity(ctx, &database.DB{Pool: pool}, "missing-activity", "user-id", nil, "on_import")
	if !errors.Is(err, ErrRulesEnginePaused) {
		t.Fatalf("ApplyRulesToActivity error = %v, want ErrRulesEnginePaused", err)
	}
}

func TestEvaluateRule(t *testing.T) {
	actMap := map[string]any{
		"sport_type": "running",
		"distance_m": float64(25000),
		"tags":       []string{"outdoor"},
	}

	tests := []struct {
		name       string
		conditions string
		want       bool
	}{
		{
			"simple eq match",
			`[{"field":"sport_type","op":"eq","value":"running"}]`,
			true,
		},
		{
			"simple eq no match",
			`[{"field":"sport_type","op":"eq","value":"cycling"}]`,
			false,
		},
		{
			"numeric gte match",
			`[{"field":"distance_m","op":"gte","value":20000}]`,
			true,
		},
		{
			"between match",
			`[{"field":"distance_m","op":"between","value":"21000,42195"}]`,
			true,
		},
		{
			"has_tag eq match",
			`[{"field":"has_tag","op":"eq","value":"outdoor"}]`,
			true,
		},
		{
			"has_tag neq match (tag absent)",
			`[{"field":"has_tag","op":"neq","value":"indoor"}]`,
			true,
		},
		{
			"has_tag neq no match (tag present)",
			`[{"field":"has_tag","op":"neq","value":"outdoor"}]`,
			false,
		},
		{
			// Empty conditions MUST be no-match (false). A User-Preview or
			// Bulk-Apply on a rule without conditions would otherwise match
			// every activity and apply destructive actions (add_tag, set_field)
			// across the whole dataset. Safer default: require explicit intent.
			"empty conditions = no-match (false)",
			`[]`,
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rule := model.AutomationRule{
				Conditions: json.RawMessage(tt.conditions), TriggerEvent: "on_import", Actions: json.RawMessage(`[{"action":"notify","params":{"template":"ok"}}]`),
			}
			if got := EvaluateRule(rule, actMap); got != tt.want {
				t.Errorf("EvaluateRule() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestResolveNameTemplate_CitySubstitution(t *testing.T) {
	actMap := map[string]any{
		"start_city": "Zürich",
	}
	result := resolveNameTemplate("Runde in {city}", actMap)
	if result != "Runde in Zürich" {
		t.Errorf("got %q, want %q", result, "Runde in Zürich")
	}
}

func TestResolveNameTemplate_DistanceSubstitution(t *testing.T) {
	actMap := map[string]any{
		"distance_m": float64(15000),
	}
	result := resolveNameTemplate("{distance_km}", actMap)
	if result != "15 km" {
		t.Errorf("got %q, want %q", result, "15 km")
	}
}

func TestResolveNameTemplate_DistanceRounding(t *testing.T) {
	actMap := map[string]any{
		"distance_m": float64(21097),
	}
	result := resolveNameTemplate("{distance_km}", actMap)
	if result != "21 km" {
		t.Errorf("got %q, want %q", result, "21 km")
	}
}

func TestResolveNameTemplate_SportSubstitution(t *testing.T) {
	actMap := map[string]any{
		"sport_type": "running",
	}
	result := resolveNameTemplate("{sport}", actMap)
	if result != "running" {
		t.Errorf("got %q, want %q", result, "running")
	}
}

func TestResolveNameTemplate_MultipleTokens(t *testing.T) {
	actMap := map[string]any{
		"start_city": "Bern",
		"distance_m": float64(5000),
		"sport_type": "cycling",
	}
	result := resolveNameTemplate("{sport} in {city} ({distance_km})", actMap)
	if result != "cycling in Bern (5 km)" {
		t.Errorf("got %q, want %q", result, "cycling in Bern (5 km)")
	}
}

func TestResolveNameTemplate_MissingCityKey(t *testing.T) {
	actMap := map[string]any{}
	result := resolveNameTemplate("{city}", actMap)
	// Missing key — empty string (use {city|fallback} to provide a default)
	if result != "" {
		t.Errorf("got %q, expected empty string for missing key", result)
	}
}

func TestResolveNameTemplate_MissingDistanceKey(t *testing.T) {
	actMap := map[string]any{}
	result := resolveNameTemplate("{distance_km}", actMap)
	if result != "" {
		t.Errorf("got %q, expected empty string for missing key", result)
	}
}

func TestResolveNameTemplate_MissingSportKey(t *testing.T) {
	actMap := map[string]any{}
	result := resolveNameTemplate("{sport}", actMap)
	if result != "" {
		t.Errorf("got %q, expected empty string for missing key", result)
	}
}

func TestResolveNameTemplate_NoPlaceholders(t *testing.T) {
	actMap := map[string]any{"start_city": "Basel"}
	result := resolveNameTemplate("Morgenrunde", actMap)
	if result != "Morgenrunde" {
		t.Errorf("got %q, want %q", result, "Morgenrunde")
	}
}

func TestResolveNameTemplate_EmptyTemplate(t *testing.T) {
	actMap := map[string]any{
		"start_city": "Luzern",
		"distance_m": float64(8000),
	}
	result := resolveNameTemplate("", actMap)
	if result != "" {
		t.Errorf("got %q, want empty string", result)
	}
}

func TestResolveNameTemplate_WrongType(t *testing.T) {
	// toFloat handles int as well as float64
	actMap := map[string]any{
		"distance_m": 10000, // int, not float64
	}
	result := resolveNameTemplate("{distance_km}", actMap)
	if result != "10 km" {
		t.Errorf("got %q, want %q", result, "10 km")
	}
}

func TestResolveNameTemplate(t *testing.T) {
	actMap := map[string]any{
		"start_city":       "München",
		"distance_m":       float64(42500),
		"sport_type":       "running",
		"elevation_gain_m": float64(1200),
		"started_at":       time.Date(2026, 3, 15, 10, 0, 0, 0, time.UTC),
	}
	tests := []struct{ tmpl, want string }{
		// Legacy aliases
		{"{city}", "München"},
		{"{distance_km}", "43 km"},
		{"{sport}", "running"},
		// New tokens
		{"{weekday}", "Sonntag"},
		{"{elevation_gain}", "1200"},
		{"{start_city}", "München"},
		// NULL fallback
		{"{start_state|unbekannt}", "unbekannt"},
		{"{start_city|egal}", "München"},
		// Combined
		{"{weekday}slauf in {city}", "Sonntagslauf in München"},
	}
	for _, tt := range tests {
		t.Run(tt.tmpl, func(t *testing.T) {
			got := resolveNameTemplate(tt.tmpl, actMap)
			if got != tt.want {
				t.Errorf("resolveNameTemplate(%q) = %q, want %q", tt.tmpl, got, tt.want)
			}
		})
	}
}

func TestRuleOccasionsAndHistory(t *testing.T) {
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		ac       applyContext
		triggers []string
		external bool
	}{
		{applyContext{trigger: "on_import", importing: true}, []string{"on_import"}, true},
		{applyContext{trigger: "on_enrichment_complete", importing: true}, []string{"on_enrichment_complete"}, true},
		{applyContext{trigger: "on_import", importing: true, reapply: true}, []string{"on_import"}, false},
		{applyContext{trigger: "on_enrichment_complete", importing: true, reapply: true}, []string{"on_enrichment_complete"}, false},
		{applyContext{trigger: "on_enrichment_complete", reapply: true}, []string{"on_enrichment_complete"}, false},
		{applyContext{trigger: "recompute"}, []string{"on_import", "on_enrichment_complete"}, false},
		{applyContext{trigger: "backfill"}, []string{"on_import", "on_enrichment_complete"}, false},
		{applyContext{trigger: "manual"}, []string{"on_import", "on_enrichment_complete", "on_manual_apply"}, false},
	} {
		if tc.ac.external() != tc.external {
			t.Errorf("%+v: external eligibility", tc.ac)
		}
		for _, trigger := range []string{"on_import", "on_enrichment_complete", "on_manual_apply", "on_gear_usage_update"} {
			for _, stamp := range []time.Time{{}, created.Add(-time.Second), created, created.Add(time.Second)} {
				for _, active := range []bool{false, true} {
					for _, variant := range []string{"normal", "retroactive", "system", "sync"} {
						rule := model.AutomationRule{CreatedAt: created, TriggerEvent: trigger, IsActive: active, ApplyRetroactive: variant == "retroactive", IsSystem: variant == "system" || variant == "sync"}
						if variant == "sync" {
							rule.SystemType = new("indoor_sync")
						}
						want := active && slices.Contains(tc.triggers, trigger) && variant != "sync" && (tc.ac.trigger == "manual" || variant != "normal" || !stamp.Before(created))
						if got := tc.ac.eligible(rule, stamp); got != want {
							t.Errorf("%+v: %s %s active=%v created=%v got %v", tc.ac, trigger, variant, active, stamp, got)
						}
					}
				}
			}
		}
	}
}
