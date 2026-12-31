package agent

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadSkillsParsesMovedYAMLs(t *testing.T) {
	skills, err := LoadSkills(repoSkillsDir(t))
	if err != nil {
		t.Fatalf("LoadSkills: %v", err)
	}

	wantNames := []string{
		"activities",
		"gear",
		"geo",
		"health",
		"photos",
		"routing",
		"segments",
		"training",
	}
	if len(skills) != len(wantNames) {
		t.Fatalf("loaded %d skills, want %d", len(skills), len(wantNames))
	}
	for _, name := range wantNames {
		if skills[name] == nil {
			t.Fatalf("missing skill %q", name)
		}
	}

	gear := skills["gear"]
	if gear.Description != "Gear, wear, mileage, maintenance, costs" {
		t.Fatalf("gear description = %q", gear.Description)
	}
	if len(gear.Tools) != 8 {
		t.Fatalf("gear tools = %d, want 8", len(gear.Tools))
	}
	if len(gear.FewShotExamples) != 4 {
		t.Fatalf("gear few-shot examples = %d, want 4", len(gear.FewShotExamples))
	}
}

func TestLoadSkillsUsesDefaultSkillsDir(t *testing.T) {
	skills, err := LoadSkills("")
	if err != nil {
		t.Fatalf("LoadSkills default dir: %v", err)
	}
	if len(skills) != 8 {
		t.Fatalf("loaded %d default skills, want 8", len(skills))
	}
}

func TestSkillGearContextStringMatchesPythonFormatting(t *testing.T) {
	skills, err := LoadSkills(repoSkillsDir(t))
	if err != nil {
		t.Fatalf("LoadSkills: %v", err)
	}

	want := strings.Join([]string{
		"## Context: Gear, wear, mileage, maintenance, costs",
		"",
		"### Schema",
		"gear: id UUID, user_id, name TEXT, type TEXT (e.g. bike.mtb/bike.gravel/shoes.running),",
		"  scope TEXT (bike/shoes/other), sub_type TEXT, brand TEXT, model TEXT,",
		"  total_distance_m FLOAT8, total_time_s BIGINT, total_elevation_gain_m FLOAT8,",
		"  total_activities INT, purchased_at DATE, retired_at DATE, is_retired BOOL,",
		"  status TEXT (active/stored/retired),",
		"  applicable_sport_predicates JSONB (sport bindings, e.g. [{sport_type:cycling}]),",
		"  attributes JSONB (type-specific fields per schema, e.g. frame_size, weight_g),",
		"  modifiers JSONB (boolean flags, e.g. {is_electric: true})",
		"gear_components: id, gear_id, name TEXT, type TEXT (chain/tire/cassette/brake_pad/…),",
		"  type_key TEXT, brand TEXT, model TEXT, total_distance_m FLOAT8, total_elevation_gain_m FLOAT8,",
		"  total_elevation_loss_m FLOAT8, total_time_s BIGINT, total_moving_time_s BIGINT, total_activities INT,",
		"  installed_at TIMESTAMPTZ, removed_at TIMESTAMPTZ, is_retired BOOL, status TEXT",
		"gear_service_events: id, component_id, interval_id, performed_at TIMESTAMPTZ,",
		"  description TEXT, notes TEXT",
		"gear_service_intervals: id UUID, component_id UUID (gear_components.id), name TEXT,",
		"  metric_key TEXT, interval_type TEXT, interval_value FLOAT8, is_recurring BOOL,",
		"  last_service_at TIMESTAMPTZ, last_service_metric_value FLOAT8,",
		"  last_service_distance_m FLOAT8, next_due_at TIMESTAMPTZ",
		"",
		"### Notes",
		"- total_time_s = operating time without pauses: device timer, else moving time, else duration",
		"- Use query_gear_maintenance first for due and overdue intervals. Its threshold_value is interval_value in SQL.",
		"- metric_key units are meters (distance_m, elevation_gain_m, elevation_loss_m), seconds (moving_time_s, elapsed_time_s),",
		"  days (elapsed_days) or activities (activity_count). Lifespan estimates do not establish configured intervals.",
		"- Running shoes: lifespan 600-1000 km (depending on model/surface)",
		"- Bike chain: ~3000-5000 km, cassette: ~10,000 km",
		"- Brake pads: ~5000-10,000 km (disc brakes)",
		"- Tires (road bike): ~3000-6000 km, MTB: ~2000-4000 km",
		"- Status: active = in use, stored = in storage, retired = decommissioned",
		"- Ambiguous names: if GET /api/gear?name=X answers with 409 and gear.name_ambiguous,",
		"  the response contains a candidates list. Then ask the user which item is meant",
		"  and repeat the call with the concrete gear_id.",
		"- gear_list filters by status, scope, or type prefix (e.g. 'bike' matches all bike.* types). Without a status filter only non-retired items are returned (is_retired=false); include_retired=true returns all.",
		"- gear_summary aggregates km/elevation gain across several gear items.",
		"- gear_component_detail shows components (chain, tires, …) with their mileage.",
		"- gear_service_events shows the maintenance history per component or gear item.",
		"- get_gear_documents: partial=true means the total leaves documents out. currencies above 0 without a total field means the totals did not fit, not that there are none. Never add amounts from extracted text.",
	}, "\n")

	if got := skills["gear"].ToContextString(); got != want {
		t.Fatalf("gear context mismatch\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestSkillGearFewShotsMatchPythonFormattingWithMultiStepExamples(t *testing.T) {
	skills, err := LoadSkills(repoSkillsDir(t))
	if err != nil {
		t.Fatalf("LoadSkills: %v", err)
	}

	want := strings.Join([]string{
		"## Examples",
		"Question: \"How many km do my running shoes have?\"",
		"→ get_gear_stats({})",
		"→ 3 active running shoes: Nike Pegasus 41 (623 km), Hoka Mach 6 (234 km), Brooks Ghost 16 (89 km).",
		"",
		"Question: \"What do the documents for my running shoes add up to?\"",
		"→ gear_list({'scope': 'shoes', 'status': 'active'})",
		"→ get_gear_documents({'gear_id': '<id from previous step>'})",
		"",
		"Question: \"How many km did I ride on all bikes last year?\"",
		"→ gear_summary({\"scope\": \"bike\", \"since\": \"2025-01-01\", \"until\": \"2026-01-01\"})",
		"→ All bikes in 2025: 12,340 km over 287 activities.",
		"",
	}, "\n")

	if got := skills["gear"].FormatFewShots(3); got != want {
		t.Fatalf("gear few shots mismatch\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestLoadSkillsReturnsErrorForMalformedYAML(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "broken.yaml"), []byte("name: [\n"), 0o600); err != nil {
		t.Fatalf("write malformed yaml: %v", err)
	}

	if _, err := LoadSkills(dir); err == nil {
		t.Fatal("LoadSkills malformed YAML error = nil")
	}
}

func repoSkillsDir(t *testing.T) string {
	t.Helper()

	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		candidate := filepath.Join(wd, "config", "agent", "skills")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
		parent := filepath.Dir(wd)
		if parent == wd {
			t.Fatalf("could not find config/agent/skills from %s", wd)
		}
		wd = parent
	}
}

func TestActivityExamplesAndPrompt(t *testing.T) {
	skills, err := LoadSkills("")
	if err != nil {
		t.Fatal(err)
	}
	activity := skills["activities"]
	if len(activity.FewShotExamples) != 6 {
		t.Fatal(activity.FewShotExamples)
	}
	examples := activity.FormatFewShots(6)
	for i, want := range []struct {
		tool string
		args map[string]any
	}{
		{"aggregate_stats", map[string]any{"metric": "total_distance", "sport_type": "running", "date_from": "2026-04-06", "date_to": "2026-04-12"}},
		{"query_activities", map[string]any{"sport_type": "running", "days": 30.0, "sort_by": "duration", "limit": 2.0}},
		{"aggregate_stats", map[string]any{"metric": "count", "sport_type": "cycling", "date_from": "2025-01-01", "date_to": "2025-12-31"}},
		{"aggregate_time_series", map[string]any{"metric": "total_distance", "bucket": "year", "sport_query": "Gravel", "tag_name": "Training", "days": 3650.0}},
		{"query_activities", map[string]any{"title_search": "Lake Loop", "date_from": "2026-04-01", "date_to": "2026-04-30"}},
		{"aggregate_stats", map[string]any{"metric": "total_distance", "sport_type": "alpine_skiing", "date_from": "2026-03-02", "date_to": "2026-03-02"}},
	} {
		ex := activity.FewShotExamples[i]
		var args map[string]any
		if err := json.Unmarshal([]byte(ex["args"].(string)), &args); err != nil {
			t.Fatal(err)
		}
		if ex["tool"] != want.tool || !maps.Equal(args, want.args) || !strings.Contains(examples, formatToolCall(want.tool, ex["args"])) {
			t.Errorf("example %d: %v", i, ex)
		}
	}
	for _, want := range []string{"date_from", "date_to", "longest", "last 30 days", "3650", "partial", "including lifts"} {
		if !strings.Contains(examples, want) {
			t.Errorf("missing %q in activity examples", want)
		}
	}
	for _, bad := range []string{"Longest:", "fastest 10k", "last 12 months", "1,847 km"} {
		if strings.Contains(examples, bad) {
			t.Errorf("unsupported example: %s", bad)
		}
	}
	profile := testProfile(6)
	profile.FewShotCount = 2
	profile.ToolExposure = ExposureFull
	prompt := BaseSystemPrompt(*profile)
	for _, want := range []string{"query_activities", "aggregate_stats", "30 days", "aggregate_time_series", "query_records", "365 days", "compare_periods", "including pauses", "total_duration_s"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("missing %q in system prompt", want)
		}
	}
	state, err := selectExposure(testCatalog(2), map[string]*Skill{"activities": activity}, profile, 64000, prompt, TurnContext{}, FirstStepTool)
	if err != nil {
		t.Fatal(err)
	}
	for _, ex := range activity.FewShotExamples[:2] {
		if !strings.Contains(state.systemPrompt(), ex["answer"].(string)) || !strings.Contains(state.systemPrompt(), formatToolCall(ex["tool"], ex["args"])) {
			t.Errorf("example missing from prompt: %v", ex)
		}
	}
}

func TestGeoDestinationExample(t *testing.T) {
	skills, err := LoadSkills(repoSkillsDir(t))
	if err != nil {
		t.Fatal(err)
	}
	geo := skills["geo"]
	if len(geo.FewShotExamples) != 4 {
		t.Fatal(geo.FewShotExamples)
	}
	example := geo.FewShotExamples[3]
	var args map[string]any
	if err := json.Unmarshal([]byte(example["args"].(string)), &args); err != nil {
		t.Fatal(err)
	}
	if example["tool"] != "search_routes" || !maps.Equal(args, map[string]any{"location_name": "Example Bay", "location_role": "end", "sport_type": "cycling", "days": 30.0}) || !strings.Contains(geo.FormatFewShots(4), formatToolCall("search_routes", example["args"])) {
		t.Errorf("destination example: %v", example)
	}
}
