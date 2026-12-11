package tools

import (
	"encoding/json"
	"testing"
)

func TestEveryToolDeclaresForeignText(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	for _, name := range reg.Names() {
		tool, _ := reg.Get(name)
		if !tool.ForeignText.Valid() {
			t.Errorf("tool %s has no explicit ForeignText (got %q)", name, tool.ForeignText)
		}
		if tool.ForeignTextFor != nil && tool.ForeignText != ForeignTextExternal {
			t.Errorf("tool %s narrows ForeignText per call, so its static value must be the worst case %q", name, ForeignTextExternal)
		}
		if tool.Permission != PermissionRead && tool.ForeignText != ForeignTextNone {
			t.Errorf("write tool %s: ForeignText = %q, want %q", name, tool.ForeignText, ForeignTextNone)
		}
	}
	for name := range toolForeignText {
		if _, ok := reg.Get(name); !ok {
			t.Errorf("toolForeignText names unregistered tool %q", name)
		}
	}
	for name := range toolForeignTextFor {
		if _, ok := reg.Get(name); !ok {
			t.Errorf("toolForeignTextFor names unregistered tool %q", name)
		}
	}
}

func TestForeignTextClassification(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	for _, name := range []string{
		"get_gear_documents", "search_documents", "search_photos_by_content",
		"geocode_place", "query_weather_at_point_time",
		"query_geo_features", "query_activity_geo_context", "query_activity_terrain_summary", "search_pois_nearby",
		"search_pois_on_route", "search_trails_by_difficulty",
		"resolve_route_place", "resolve_route_feature", "query_segments", "run_sql",
	} {
		tool, _ := reg.Get(name)
		if got := tool.ResultForeignText(json.RawMessage(`{}`)); got != ForeignTextExternal {
			t.Errorf("%s: ResultForeignText = %q, want external", name, got)
		}
	}
	for _, name := range []string{"query_activities", "get_activity_detail", "gear_list", "get_health_status"} {
		tool, _ := reg.Get(name)
		if got := tool.ResultForeignText(json.RawMessage(`{}`)); got != ForeignTextNone {
			t.Errorf("%s: ResultForeignText = %q, want none", name, got)
		}
	}
}

func TestResolveEntityForeignTextPerEntityType(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	tool, _ := reg.Get("resolve_entity")
	for args, want := range map[string]ForeignText{
		`{"entity_type":"activity","query":"loop"}`:  ForeignTextNone,
		`{"entity_type":"gear","query":"bike"}`:      ForeignTextNone,
		`{"entity_type":"tag","query":"sample"}`:     ForeignTextNone,
		`{"entity_type":"route","query":"ridge"}`:    ForeignTextNone,
		`{"entity_type":"segment","query":"climb"}`:  ForeignTextExternal,
		`{"entity_type":"unknown","query":"x"}`:      ForeignTextExternal,
		`not json`:                                   ForeignTextExternal,
		`{"query":"missing type"}`:                   ForeignTextExternal,
		`{"entity_type":["activity"],"query":"odd"}`: ForeignTextExternal,
	} {
		if got := tool.ResultForeignText(json.RawMessage(args)); got != want {
			t.Errorf("resolve_entity %s: ResultForeignText = %q, want %q", args, got, want)
		}
	}
}

func TestAgentServiceStatusForeignTextPerCall(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	tool, _ := reg.Get("get_agent_service_status")
	for args, want := range map[string]ForeignText{
		`{}`:                             ForeignTextNone,
		`{"services":["weather"]}`:       ForeignTextNone,
		`{"points":[{"lat":1,"lng":2}]}`: ForeignTextNone,
		`{"bbox":{"min_lat":1,"min_lng":2,"max_lat":3,"max_lng":4}}`:          ForeignTextNone,
		`{"services":["geocoding"],"points":[{"ref":"r1"}]}`:                  ForeignTextNone,
		`{"points":[{"ref":"r1"}]}`:                                           ForeignTextExternal,
		`{"services":["coverage"],"points":[{"lat":1,"lng":2},{"ref":"r1"}]}`: ForeignTextExternal,
		`not json`:                ForeignTextExternal,
		`{"points":"not a list"}`: ForeignTextExternal,
	} {
		if got := tool.ResultForeignText(json.RawMessage(args)); got != want {
			t.Errorf("get_agent_service_status %s: ResultForeignText = %q, want %q", args, got, want)
		}
	}
}

func TestResultForeignTextFailsClosed(t *testing.T) {
	undeclared := &Tool{Name: "undeclared_read", Permission: PermissionRead}
	if got := undeclared.ResultForeignText(nil); got != ForeignTextExternal {
		t.Fatalf("undeclared tool: ResultForeignText = %q, want external", got)
	}
	invalid := &Tool{Name: "invalid_read", Permission: PermissionRead, ForeignText: "maybe"}
	if got := invalid.ResultForeignText(nil); got != ForeignTextExternal {
		t.Fatalf("invalid value: ResultForeignText = %q, want external", got)
	}
	badNarrowing := &Tool{Name: "bad_narrowing", ForeignText: ForeignTextExternal, ForeignTextFor: func(json.RawMessage) ForeignText { return "" }}
	if got := badNarrowing.ResultForeignText(nil); got != ForeignTextExternal {
		t.Fatalf("invalid narrowing: ResultForeignText = %q, want external", got)
	}
	var nilTool *Tool
	if got := nilTool.ResultForeignText(nil); got != ForeignTextExternal {
		t.Fatalf("nil tool: ResultForeignText = %q, want external", got)
	}
}
