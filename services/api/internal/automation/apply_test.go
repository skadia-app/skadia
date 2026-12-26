package automation

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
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
	const (
		outdoorID = "00000000-0000-4000-8000-000000000011"
		indoorID  = "00000000-0000-4000-8000-000000000012"
	)
	actMap := map[string]any{
		"sport_type": "running",
		"distance_m": float64(25000),
		"tag_ids":    []string{outdoorID},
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
			`[{"field":"has_tag","op":"eq","value":"` + outdoorID + `"}]`,
			true,
		},
		{
			"has_tag neq match (tag absent)",
			`[{"field":"has_tag","op":"neq","value":"` + indoorID + `"}]`,
			true,
		},
		{
			"has_tag neq no match (tag present)",
			`[{"field":"has_tag","op":"neq","value":"` + outdoorID + `"}]`,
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

func resolveNameTemplate(tmpl string, input map[string]any) string {
	return rules.RenderTemplate(tmpl, input, rules.TemplateOptions{})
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
		{applyContext{trigger: "on_import", deferGearTotals: true, allowExternal: true}, []string{"on_import"}, true},
		{applyContext{trigger: "on_enrichment_complete", deferGearTotals: true, allowExternal: true}, []string{"on_enrichment_complete"}, true},
		{applyContext{trigger: "on_import", deferGearTotals: true}, []string{"on_import"}, false},
		{applyContext{trigger: "on_enrichment_complete", deferGearTotals: true}, []string{"on_enrichment_complete"}, false},
		{applyContext{trigger: "on_enrichment_complete"}, []string{"on_enrichment_complete"}, false},
		{applyContext{trigger: "on_import", allowExternal: true}, []string{"on_import"}, true},
		{applyContext{trigger: "recompute", allowExternal: true}, []string{"on_import", "on_enrichment_complete"}, false},
		{applyContext{trigger: "backfill"}, []string{"on_import", "on_enrichment_complete"}, false},
		{applyContext{trigger: "manual", allowExternal: true}, []string{"on_import", "on_enrichment_complete", "on_manual_apply"}, false},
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

func TestPreviewGuardsStateModifierEligibilityAndOverride(t *testing.T) {
	customID := uuid.NewString()
	ebikeID := uuid.NewString()
	virtualID := uuid.NewString()

	baseGuards := RuleEvalState{
		lookup: StateLookup{tags: map[string]tagInfo{
			customID:  {name: "Custom", system: false},
			ebikeID:   {name: "E-Bike", system: true, systemCode: "is_electric"},
			virtualID: {name: "virtuell", system: true, systemCode: "is_virtual"},
		}},
		assigned: map[string]string{virtualID: "system"},
		removed:  []string{customID, ebikeID},
		values:   map[string]any{"sport_type": "running", "is_virtual": true},
	}

	// Custom tag suppressed by activity_tag_removals unless override is enabled.
	customRule := model.AutomationRule{ID: uuid.NewString(), Name: "Add Custom"}
	customDecision := rules.Decision{
		Status:      "matched",
		BranchIndex: -1,
		Actions:     []rules.Action{{Action: "add_tag", Params: json.RawMessage(`{"tag_id":"` + customID + `"}`)}},
	}
	blocked := baseGuards.fork(baseGuards.values).state(customRule, customDecision, map[string]any{})
	if len(blocked.Effects) != 1 || blocked.Effects[0].Executable || blocked.Effects[0].Reason != "removed_by_user" {
		t.Fatalf("without override: effects = %+v, want Executable=false Reason=removed_by_user", blocked.Effects)
	}

	overrideGuards := baseGuards
	overrideGuards.overrideTagRemovals = true
	overridden := overrideGuards.fork(baseGuards.values).state(customRule, customDecision, map[string]any{})
	if len(overridden.Effects) != 1 || !overridden.Effects[0].Executable || overridden.Effects[0].Reason != "" {
		t.Fatalf("with override: effects = %+v, want Executable=true Reason=\"\"", overridden.Effects)
	}

	// is_electric add on running is rejected as ineligible_sport even with overrideTagRemovals=true.
	ebikeRule := model.AutomationRule{ID: uuid.NewString(), Name: "Add E-Bike"}
	ebikeDecision := rules.Decision{
		Status:      "matched",
		BranchIndex: -1,
		Actions:     []rules.Action{{Action: "add_tag", Params: json.RawMessage(`{"tag_id":"` + ebikeID + `"}`)}},
	}
	for _, ov := range []bool{false, true} {
		g := baseGuards
		g.overrideTagRemovals = ov
		res := g.fork(baseGuards.values).state(ebikeRule, ebikeDecision, map[string]any{})
		if len(res.Effects) != 1 || res.Effects[0].Executable || res.Effects[0].Reason != "ineligible_sport" {
			t.Fatalf("ebike on running (override=%v): effects = %+v, want Executable=false Reason=ineligible_sport", ov, res.Effects)
		}
	}

	// is_virtual remove on a virtual activity is rejected as protected_modifier.
	virtualRule := model.AutomationRule{ID: uuid.NewString(), Name: "Remove Virtual"}
	virtualDecision := rules.Decision{
		Status:      "matched",
		BranchIndex: -1,
		Actions:     []rules.Action{{Action: "remove_tag", Params: json.RawMessage(`{"tag_id":"` + virtualID + `"}`)}},
	}
	res := baseGuards.fork(baseGuards.values).state(virtualRule, virtualDecision, map[string]any{})
	if len(res.Effects) != 1 || res.Effects[0].Executable || res.Effects[0].Reason != "protected_modifier" {
		t.Fatalf("remove is_virtual on virtual activity: effects = %+v, want Executable=false Reason=protected_modifier", res.Effects)
	}
}

func TestPreviewGuardsReevaluateSportAndVirtualProtection(t *testing.T) {
	action := func(name, params string) rules.Action {
		return rules.Action{Action: name, Params: json.RawMessage(params)}
	}
	virtual := action("set_virtual", `{"virtual":true}`)
	clearExclusion := action("set_field", `{"field":"exclude_from_heatmap","value":false}`)
	guards := RuleEvalState{}.fork(map[string]any{"is_virtual": true, "exclude_from_heatmap": false})
	check := func(a rules.Action, reason string) {
		t.Helper()
		d := rules.Decision{Status: "matched", BranchIndex: -1, Actions: []rules.Action{a}}
		effects := guards.state(model.AutomationRule{}, d, nil).Effects
		if len(effects) != 1 || effects[0].Reason != reason || effects[0].Executable != (reason == "") {
			t.Fatalf("%s %s: effects=%+v, want reason %q", a.Action, a.Params, effects, reason)
		}
	}
	check(virtual, "")
	check(virtual, "unchanged")
	check(clearExclusion, "protected_modifier")
	check(action("set_virtual", `{"virtual":false}`), "")
	if guards.values["exclude_from_heatmap"] != true {
		t.Fatal("clearing virtual also cleared the heatmap exclusion")
	}
	check(clearExclusion, "")
	check(clearExclusion, "unchanged")

	check(action("set_sport_type", `{"sport_type":"multisport"}`), "")
	cycling := action("set_sport_type", `{"sport_type":"cycling"}`)
	check(cycling, "manual_assignment")
	guards = RuleEvalState{}.fork(map[string]any{"sport_type": "multisport", "is_multisport_child": true})
	check(cycling, "")

	tagID := uuid.NewString()
	guards = RuleEvalState{
		lookup:  StateLookup{tags: map[string]tagInfo{tagID: {system: true, systemCode: "is_electric"}}},
		removed: []string{tagID},
	}.fork(map[string]any{"sport_type": "running", "is_electric": true})
	addElectric := action("add_tag", `{"tag_id":"`+tagID+`"}`)
	check(addElectric, "ineligible_sport")
	check(cycling, "")
	check(addElectric, "unchanged")
	check(action("set_sport_type", `{"sport_type":"running"}`), "")
	if guards.assigned[tagID] != "" || guards.values["is_electric"] != true {
		t.Fatal("leaving cycling should remove the tag and preserve the electric flag")
	}
}

func newRemovalPreviewFixture(t *testing.T) (*database.DB, string, string) {
	t.Helper()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, email) VALUES ($1, $2, $3)`,
		userID, "ovr_"+userID[:8], "ovr_"+userID[:8]+"@example.test"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	testdb.CleanupUserJobs(t, pool, userID)
	t.Cleanup(func() {
		for _, query := range []string{
			`DELETE FROM activities WHERE user_id = $1`,
			`DELETE FROM counting_changes WHERE user_id = $1`,
			`UPDATE tags SET is_system = false, system_code = NULL WHERE user_id = $1`,
			`DELETE FROM users WHERE id = $1`,
		} {
			if _, err := pool.Exec(ctx, query, userID); err != nil {
				t.Errorf("clean up preview fixture: %v", err)
			}
		}
	})

	ebikeTagID, _, err := database.EnsureSystemTagTx(ctx, pool, userID, "is_electric", "E-Bike", "#16A34A", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatalf("EnsureSystemTagTx is_electric: %v", err)
	}

	return db, userID, ebikeTagID
}

func TestSimulateAndApplyManualSportAndVirtualGuards(t *testing.T) {
	db, userID, tagID := newRemovalPreviewFixture(t)
	ctx := context.Background()
	manualID, editableID := uuid.NewString(), uuid.NewString()
	for _, id := range []string{manualID, editableID} {
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO activities (id, user_id, sport_type, sport_type_is_manual, is_virtual, exclude_from_heatmap, started_at)
			VALUES ($1, $2, 'running', $3, true, true, now())`, id, userID, id == manualID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2)`, id, tagID); err != nil {
			t.Fatal(err)
		}
	}
	rule, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:            "Classify virtual rides",
		TriggerEvent:    "on_manual_apply",
		ConditionsLogic: "and",
		Conditions:      json.RawMessage(`[{"field":"is_virtual","op":"eq","value":true}]`),
		Actions: json.RawMessage(`[
			{"action":"set_sport_type","params":{"sport_type":"cycling"}},
			{"action":"add_tag","params":{"tag_id":"` + tagID + `"}},
			{"action":"set_field","params":{"field":"exclude_from_heatmap","value":false}}
		]`),
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, override := range []bool{false, true} {
		opts := ApplyOptions{OverrideTagRemovals: override}
		wantRemoved := 1
		if override {
			wantRemoved = 0
		}
		for _, compare := range []bool{false, true} {
			sim, err := SimulateSavedRulesWithOptions(ctx, db, userID, rule.ID, compare, 0, 2, opts)
			if err != nil {
				t.Fatal(err)
			}
			matches := sim["matches"].([]map[string]any)
			if len(matches) != 2 || sim["suppressed_tag_removals_total"] != wantRemoved || sim["suppressed_tag_removal_activities_total"] != wantRemoved {
				t.Fatalf("compare=%v override=%v: only the editable ride should count a removal without override: %+v", compare, override, sim)
			}
			for _, match := range matches {
				manual := match["activity_id"] == manualID
				hits := match["rules"].([]map[string]any)
				if len(hits) != 3 || hits[0]["suppressed"] != manual || hits[1]["suppressed"] != (manual || !override) || hits[2]["suppressed"] != true {
					t.Fatalf("compare=%v override=%v manual=%v: unexpected actions %+v", compare, override, manual, hits)
				}
			}
		}
		changed, err := ApplyRulesToActivityWithOptions(ctx, db, manualID, userID, []model.AutomationRule{*rule}, Manual, opts)
		if err != nil || changed {
			t.Fatalf("override=%v: protected activity changed=%v err=%v", override, changed, err)
		}
	}

	changed, err := ApplyRulesToActivityWithOptions(ctx, db, editableID, userID, []model.AutomationRule{*rule}, Manual, ApplyOptions{OverrideTagRemovals: true})
	if err != nil || !changed {
		t.Fatalf("editable activity changed=%v err=%v", changed, err)
	}
	for _, id := range []string{manualID, editableID} {
		var cycling, excluded, linked, removed bool
		if err := db.Pool.QueryRow(ctx, `
			SELECT sport_type = 'cycling', exclude_from_heatmap,
				EXISTS (SELECT FROM activity_tags WHERE activity_id=a.id AND tag_id=$3),
				EXISTS (SELECT FROM activity_tag_removals WHERE activity_id=a.id AND tag_id=$3)
			FROM activities a WHERE a.id=$1 AND a.user_id=$2`, id, userID, tagID).Scan(&cycling, &excluded, &linked, &removed); err != nil {
			t.Fatal(err)
		}
		if cycling != (id == editableID) || !excluded || linked != cycling || removed == cycling {
			t.Fatalf("manual=%v: cycling=%v excluded=%v linked=%v removed=%v", id == manualID, cycling, excluded, linked, removed)
		}
	}
}

func TestSimulateAndApplyOverrideTagRemovalsAndAggregateCount(t *testing.T) {
	db, userID, ebikeTagID := newRemovalPreviewFixture(t)
	pool := db.Pool
	ctx := context.Background()

	var customTagID string
	if err := pool.QueryRow(ctx,
		`INSERT INTO tags (user_id, name, color, is_system) VALUES ($1, 'CustomAuto', '#10B981', false) RETURNING id::text`,
		userID,
	).Scan(&customTagID); err != nil {
		t.Fatalf("insert custom tag: %v", err)
	}

	// Create 3 running activities; 2 have customTagID removed, and all 3 match the rule.
	actIDs := make([]string, 3)
	for i := range 3 {
		actIDs[i] = uuid.NewString()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activities (id, user_id, sport_type, started_at, distance_m)
			 VALUES ($1, $2, 'running', NOW() - ($3 * interval '1 hour'), 5000)`,
			actIDs[i], userID, i,
		); err != nil {
			t.Fatalf("insert activity %d: %v", i, err)
		}
	}
	for _, id := range actIDs[:2] {
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2)`,
			id, customTagID,
		); err != nil {
			t.Fatalf("insert removal for %s: %v", id, err)
		}
	}
	// Also seed a removal for ebikeTagID on actIDs[2] (running): invalid modifier
	// add must be rejected as ineligible_sport, NOT counted in suppressed_tag_removals_total.
	if _, err := pool.Exec(ctx,
		`INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2)`,
		actIDs[2], ebikeTagID,
	); err != nil {
		t.Fatalf("insert ebike removal: %v", err)
	}

	rule, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:             "Tag CustomAuto and E-Bike",
		TriggerEvent:     "on_import",
		ApplyRetroactive: true,
		ConditionsLogic:  "and",
		Conditions:       json.RawMessage(`[{"field":"distance_m","op":"gt","value":1000}]`),
		Actions: json.RawMessage(`[
			{"action":"add_tag","params":{"tag_id":"` + customTagID + `"}},
			{"action":"add_tag","params":{"tag_id":"` + ebikeTagID + `"}}
		]`),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}

	// Paginated dry-run (limit=1) must still report authoritative aggregate counts
	// across ALL 3 evaluated activities in both compare=false and compare=true.
	for _, compare := range []bool{false, true} {
		sim, err := SimulateSavedRulesWithOptions(ctx, db, userID, rule.ID, compare, 0, 1, ApplyOptions{})
		if err != nil {
			t.Fatalf("SimulateSavedRulesWithOptions(compare=%v, override=false): %v", compare, err)
		}
		if got := sim["suppressed_tag_removals_total"]; got != 2 {
			t.Fatalf("compare=%v override=false: suppressed_tag_removals_total = %v, want 2", compare, got)
		}
		if got := sim["suppressed_tag_removal_activities_total"]; got != 2 {
			t.Fatalf("compare=%v override=false: suppressed_tag_removal_activities_total = %v, want 2", compare, got)
		}

		simOvr, err := SimulateSavedRulesWithOptions(ctx, db, userID, rule.ID, compare, 0, 1, ApplyOptions{OverrideTagRemovals: true})
		if err != nil {
			t.Fatalf("SimulateSavedRulesWithOptions(compare=%v, override=true): %v", compare, err)
		}
		if got := simOvr["suppressed_tag_removals_total"]; got != 0 {
			t.Fatalf("compare=%v override=true: suppressed_tag_removals_total = %v, want 0", compare, got)
		}
		if got := simOvr["suppressed_tag_removal_activities_total"]; got != 0 {
			t.Fatalf("compare=%v override=true: suppressed_tag_removal_activities_total = %v, want 0", compare, got)
		}
	}

	// Non-manual triggers ignore OverrideTagRemovals=true and keep customTagID suppressed.
	for _, occ := range []Occasion{Import, Enriched, Recompute, Backfill} {
		changed, err := ApplyRulesToActivityWithOptions(ctx, db, actIDs[0], userID, []model.AutomationRule{*rule}, occ, ApplyOptions{OverrideTagRemovals: true})
		if err != nil {
			t.Fatalf("ApplyRulesToActivityWithOptions(%s): %v", occ, err)
		}
		if changed {
			t.Fatalf("occasion %s mutated activity despite removal history and ineligible e-bike modifier", occ)
		}
	}

	// Manual trigger without override keeps customTagID suppressed.
	changed, err := ApplyRulesToActivityWithOptions(ctx, db, actIDs[0], userID, []model.AutomationRule{*rule}, Manual, ApplyOptions{})
	if err != nil {
		t.Fatalf("Manual without override: %v", err)
	}
	if changed {
		t.Fatalf("Manual without override mutated activity unexpectedly")
	}

	// Manual trigger WITH override re-attaches customTagID and clears its removal row,
	// while rejecting is_electric on running without touching e-bike junction or removal.
	changed, err = ApplyRulesToActivityWithOptions(ctx, db, actIDs[0], userID, []model.AutomationRule{*rule}, Manual, ApplyOptions{OverrideTagRemovals: true})
	if err != nil {
		t.Fatalf("Manual with override: %v", err)
	}
	if !changed {
		t.Fatalf("Manual with override: changed=false, want true")
	}
	var customLinked, customRemoval, ebikeLinked bool
	if err := pool.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2),
		       EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2),
		       EXISTS(SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $3)
	`, actIDs[0], customTagID, ebikeTagID).Scan(&customLinked, &customRemoval, &ebikeLinked); err != nil {
		t.Fatal(err)
	}
	if !customLinked || customRemoval || ebikeLinked {
		t.Fatalf("post-override state: customLinked=%v customRemoval=%v ebikeLinked=%v, want true/false/false",
			customLinked, customRemoval, ebikeLinked)
	}
}

func TestRulesAndPreviewRespectFusionPrimaryGear(t *testing.T) {
	db, ctx := openAutomationTestDB(t)
	owner := insertAutomationTestUser(t, db, ctx)

	var fusionGear, ruleGear string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Fusion Bike','bike','bike') RETURNING id`, owner).Scan(&fusionGear); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Rule Bike','bike','bike') RETURNING id`, owner).Scan(&ruleGear); err != nil {
		t.Fatal(err)
	}

	fusionAct := insertTagConditionActivity(t, db, ctx, owner, "cycling")
	ruleAct := insertTagConditionActivity(t, db, ctx, owner, "cycling")
	if _, err := database.SetPrimaryGearForActivityTx(ctx, db.Pool, fusionAct, fusionGear, "fusion"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.SetPrimaryGearForActivityTx(ctx, db.Pool, ruleAct, fusionGear, "rule"); err != nil {
		t.Fatal(err)
	}

	gearRule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
		Name:             "Assign Rule Bike",
		Priority:         1,
		TriggerEvent:     "on_enrichment_complete",
		ApplyRetroactive: true,
		Conditions:       json.RawMessage(`[{"field":"sport_type","op":"eq","value":"cycling"}]`),
		Actions:          json.RawMessage(`[{"action":"set_gear","params":{"gear_id":"` + ruleGear + `"}}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	cascadeRule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
		Name:             "Cascade On Rule Bike",
		Priority:         2,
		TriggerEvent:     "on_enrichment_complete",
		ApplyRetroactive: true,
		Conditions:       json.RawMessage(`[{"field":"gear_id","op":"eq","value":"` + ruleGear + `"}]`),
		Actions:          json.RawMessage(`[{"action":"set_name","params":{"template":"Switched to {gear_name}"}}]`),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Preview (compare=false and compare=true) must mark fusion gear as protected
	// and must not trigger the cascading rule on the fusion activity, while still
	// executing both rules on the rule-sourced control activity.
	for _, compare := range []bool{false, true} {
		sim, err := SimulateSavedRules(ctx, db, owner, "", compare, 0, 10)
		if err != nil {
			t.Fatalf("SimulateSavedRules(compare=%v): %v", compare, err)
		}
		matches := sim["matches"].([]map[string]any)
		byAct := map[string][]map[string]any{}
		for _, m := range matches {
			byAct[m["activity_id"].(string)] = m["rules"].([]map[string]any)
		}
		fusionHits := byAct[fusionAct]
		if len(fusionHits) != 1 || fusionHits[0]["rule_name"] != "Assign Rule Bike" || fusionHits[0]["suppressed"] != true || fusionHits[0]["reason"] != "manual_assignment" {
			t.Fatalf("compare=%v fusion preview hits = %+v, want 1 suppressed manual_assignment hit", compare, fusionHits)
		}
		ruleHits := byAct[ruleAct]
		if len(ruleHits) != 2 || ruleHits[0]["suppressed"] != false || ruleHits[1]["rule_name"] != "Cascade On Rule Bike" || ruleHits[1]["suppressed"] != false {
			t.Fatalf("compare=%v rule preview hits = %+v, want 2 executable hits", compare, ruleHits)
		}
		if compare {
			diff, ok := sim["comparison"].(comparison)
			if !ok {
				t.Fatalf("compare=true: comparison has type %T, want comparison", sim["comparison"])
			}
			// Legacy vs. current matchers must emit zero diffs for fusionAct;
			// only ruleAct's cascading title rule appears as added (legacy has no cascade).
			if diff.Added != 1 || diff.Removed != 0 || diff.Changed != 0 || diff.Skipped != 0 || len(diff.Items) != 1 {
				t.Fatalf("compare=true: unexpected comparison diff = %+v", diff)
			}
			if item := diff.Items[0]; item.ActivityID != ruleAct || item.RuleID != cascadeRule.ID || item.Kind != "added" {
				t.Fatalf("compare=true: unexpected diff item = %+v, want ruleAct (%s) / cascadeRule (%s) / added", item, ruleAct, cascadeRule.ID)
			}
		}
	}

	allRules, err := db.ListRules(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}

	// Live execution (on_enrichment_complete and manual) must preserve fusion gear
	// and skip cascading rules.
	for _, occ := range []Occasion{Enriched, Manual} {
		changed, err := ApplyRulesToActivity(ctx, db, fusionAct, owner, allRules, occ)
		if err != nil {
			t.Fatalf("ApplyRulesToActivity(fusion, %s): %v", occ, err)
		}
		if changed {
			t.Fatalf("ApplyRulesToActivity(fusion, %s) changed=true, want false", occ)
		}
	}
	var gotGear, gotSource string
	if err := db.Pool.QueryRow(ctx, `SELECT gear_id::text, source FROM activity_gear_assignments WHERE activity_id=$1 AND role_key='primary'`, fusionAct).Scan(&gotGear, &gotSource); err != nil {
		t.Fatal(err)
	}
	if gotGear != fusionGear || gotSource != "fusion" {
		t.Fatalf("fusion activity gear = %s/%s, want %s/fusion", gotGear, gotSource, fusionGear)
	}
	var timesApplied int
	if err := db.Pool.QueryRow(ctx, `SELECT times_applied FROM automation_rules WHERE id=$1`, gearRule.ID).Scan(&timesApplied); err != nil {
		t.Fatal(err)
	}
	if timesApplied != 0 {
		t.Fatalf("gearRule times_applied = %d after fusion-only runs, want 0", timesApplied)
	}

	// Control activity with source='rule' is updated and cascades.
	changed, err := ApplyRulesToActivity(ctx, db, ruleAct, owner, allRules, Enriched)
	if err != nil {
		t.Fatalf("ApplyRulesToActivity(rule, Enriched): %v", err)
	}
	if !changed {
		t.Fatalf("ApplyRulesToActivity(rule, Enriched) changed=false, want true")
	}
	if err := db.Pool.QueryRow(ctx, `SELECT gear_id::text, source FROM activity_gear_assignments WHERE activity_id=$1 AND role_key='primary'`, ruleAct).Scan(&gotGear, &gotSource); err != nil {
		t.Fatal(err)
	}
	if gotGear != ruleGear || gotSource != "rule" {
		t.Fatalf("rule activity gear = %s/%s, want %s/rule", gotGear, gotSource, ruleGear)
	}
	input, err := db.GetOwnedRuleInput(ctx, owner, ruleAct)
	if err != nil {
		t.Fatal(err)
	}
	if input["title"] != "Switched to Rule Bike" {
		t.Fatalf("rule activity title = %v, want Switched to Rule Bike", input["title"])
	}
}

func TestCountingRulePreviewAndApply(t *testing.T) {
	db, userID, _ := newRemovalPreviewFixture(t)
	ctx := t.Context()
	id := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, is_virtual, exclude_from_heatmap, exclude_from_gear, started_at)
		VALUES ($1, $2, 'cycling', true, true, true, now())`, id, userID); err != nil {
		t.Fatal(err)
	}
	rule, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name: "Count virtual rides selectively", TriggerEvent: "on_manual_apply",
		Conditions: json.RawMessage(`[{"field":"is_virtual","op":"eq","value":true}]`),
		Actions: json.RawMessage(`[
			{"action":"set_field","params":{"field":"exclude_from_stats","value":true}},
			{"action":"set_counting","params":{"areas":["load","heatmap","gear"],"counts":true}}
		]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	preview, err := SimulateSavedRules(ctx, db, userID, rule.ID, true, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	matches := preview["matches"].([]map[string]any)
	if len(matches) != 1 {
		t.Fatalf("matches = %+v", matches)
	}
	hits := matches[0]["rules"].([]map[string]any)
	if len(hits) != 8 || hits[5]["suppressed"] != false || hits[6]["reason"] != "protected_modifier" || hits[7]["suppressed"] != false {
		t.Fatalf("preview = %+v", hits)
	}

	var changes database.RuleChanges
	changed, err := ApplyRulesToActivityWithOptions(ctx, db, id, userID, []model.AutomationRule{*rule}, Manual, ApplyOptions{Changes: &changes})
	if err != nil || !changed || changes != (database.RuleChanges{Sidecar: true}) {
		t.Fatalf("changed = %v, changes = %+v, error = %v", changed, changes, err)
	}
	var expected bool
	var queued int
	if err := db.Pool.QueryRow(ctx, `
		SELECT exclude_from_totals AND NOT exclude_from_load AND exclude_from_records
		       AND exclude_from_segments AND exclude_from_places AND exclude_from_heatmap AND NOT exclude_from_gear,
		       (SELECT count(*) FROM counting_changes WHERE activity_id = $1 AND user_id = $2)
		FROM activities WHERE id = $1 AND user_id = $2`, id, userID).Scan(&expected, &queued); err != nil {
		t.Fatal(err)
	}
	if !expected || queued != 2 {
		t.Fatalf("expected exclusions = %v, queued rows = %d, want one row per action", expected, queued)
	}
}
