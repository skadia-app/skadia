package tools

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

func catalogTestRegistry() *Registry {
	reg := NewRegistry()
	RegisterAll(reg)
	return reg
}

func writeToolNames(reg *Registry) []string {
	return slices.DeleteFunc(allWriteToolNames(reg), func(name string) bool { tool, _ := reg.Get(name); return tool.Audience == AudienceExternal })
}

func allWriteToolNames(reg *Registry) []string {
	var names []string
	for _, name := range reg.Names() {
		if tool, _ := reg.Get(name); tool.Permission != PermissionRead {
			names = append(names, name)
		}
	}
	return names
}

// assistantWriteToolNames leaves out the changes only programs outside can make.
func assistantWriteToolNames(reg *Registry) []string {
	return slices.DeleteFunc(writeToolNames(reg), func(name string) bool {
		tool, _ := reg.Get(name)
		return !tool.Audience.includes(agent.Assistant())
	})
}

func TestToolRequiresNameRegisteredTools(t *testing.T) {
	reg := catalogTestRegistry()
	for _, name := range reg.Names() {
		tool, _ := reg.Get(name)
		for _, dep := range tool.Requires {
			if _, ok := reg.Get(dep); !ok {
				t.Errorf("%s requires unregistered tool %q", name, dep)
			}
		}
	}
	// The workflow dependencies named for bulk writes must hold.
	want := map[string]string{
		"bulk_tag_activities":                 "preview_activity_selection",
		"batch_set_activity_gear":             "preview_activity_selection",
		"start_recompute_activities":          "preview_activity_selection",
		"apply_automation_rule_retroactively": "dry_run_rule",
	}
	for tool, dep := range want {
		if !slices.Contains(reg.RequiresClosure(tool), dep) {
			t.Errorf("%s must require %s", tool, dep)
		}
	}
	if got := reg.RequiresClosure("plan_route_between"); !slices.Contains(got, "get_routing_coverage") || !slices.Contains(got, "get_agent_service_status") {
		t.Errorf("plan_route_between requires %v", got)
	}
}

func checkAssistantCatalog(t *testing.T, reg *Registry, catalog agent.ToolCatalog) {
	t.Helper()
	for _, name := range reg.Names() {
		tool, _ := reg.Get(name)
		if offers(catalog, name) != tool.Audience.includes(agent.Assistant()) {
			t.Errorf("wrong visibility for %s in full assistant catalog: %s", name, catalog.Unavailable[name])
		}
	}
}

var largeProfile = agent.ProfileResolution{BudgetProfile: "large", CapabilityProfile: "large"}

func TestCatalogVisibilityAndReasons(t *testing.T) {
	reg := catalogTestRegistry()

	none := reg.Catalog(agent.ToolCatalogRequest{Access: agent.Assistant(), SQLEnabled: true}, defaultRights(), nil)
	writeCount := len(assistantWriteToolNames(reg))
	if none.DisabledWrites != writeCount {
		t.Errorf("DisabledWrites = %d, want %d", none.DisabledWrites, writeCount)
	}
	for _, info := range none.Visible {
		if info.Write {
			t.Errorf("write tool %s visible without permission", info.Name)
		}
	}
	if none.Unavailable["update_gear_metadata"] != agent.ToolUnavailableDisabledByUser {
		t.Errorf("update_gear_metadata reason = %q", none.Unavailable["update_gear_metadata"])
	}

	all := reg.Catalog(agent.ToolCatalogRequest{Profile: largeProfile, Access: agent.Assistant(), SQLEnabled: true, IsAdmin: true}, defaultRights(writeToolNames(reg)...), nil)
	if all.DisabledWrites != 0 {
		t.Errorf("DisabledWrites = %d with all writes enabled", all.DisabledWrites)
	}
	checkAssistantCatalog(t, reg, all)

	noSQL := reg.Catalog(agent.ToolCatalogRequest{Access: agent.Assistant(), SQLEnabled: false, IsAdmin: true}, defaultRights(writeToolNames(reg)...), nil)
	for _, info := range noSQL.Visible {
		if info.Name == "run_sql" {
			t.Fatal("run_sql visible with the SQL agent disabled")
		}
	}
	if noSQL.Unavailable["run_sql"] != agent.ToolUnavailableDisabledByUser {
		t.Errorf("run_sql reason = %q", noSQL.Unavailable["run_sql"])
	}

	capped := reg.Catalog(agent.ToolCatalogRequest{Access: agent.Assistant(), SQLEnabled: true}, defaultRights(writeToolNames(reg)...), func(tool *Tool) error {
		if tool.Name == "search_documents" {
			return errors.New("documents_disabled")
		}
		return nil
	})
	if capped.Unavailable["search_documents"] != agent.ToolUnavailableCapabilityUnavailable {
		t.Errorf("search_documents reason = %q", capped.Unavailable["search_documents"])
	}
	for name, tool := range reg.tools {
		if tool.RequiresAdmin && capped.Unavailable[name] != agent.ToolUnavailableAdminOnly {
			t.Errorf("%s reason for non-admin = %q", name, capped.Unavailable[name])
		}
	}
}

func TestAreaSkillsNameKnownAreas(t *testing.T) {
	for area := range agent.AreaSkills() {
		if !ToolGroup(area).known() {
			t.Errorf("skill mapping names unknown area %q", area)
		}
	}
}

func TestCatalogSeparatesPreviewsFromReads(t *testing.T) {
	reg := catalogTestRegistry()
	visible := reg.Catalog(agent.ToolCatalogRequest{Access: agent.Assistant()}, defaultRights(), nil)
	hidden := reg.Catalog(agent.ToolCatalogRequest{Access: agent.Assistant()}, defaultRights(), func(*Tool) error { return errors.New("unavailable") })
	for _, name := range []string{"plan_route", "plan_route_between", "suggest_route_goal", "dry_run_rule", "preview_activity_selection"} {
		listed := slices.ContainsFunc(visible.Visible, func(info agent.ToolInfo) bool { return info.Name == name && info.Preview })
		if !listed || visible.ReadTools[name] || hidden.ReadTools[name] || !hidden.PreviewTools[name] {
			t.Errorf("%s must be a preview even when unavailable", name)
		}
	}
	if !hidden.ReadTools["search_routes"] || hidden.PreviewTools["search_routes"] {
		t.Error("route search must remain a read")
	}
}

func TestRoutePreviewRuntimeStatus(t *testing.T) {
	reg := catalogTestRegistry()
	plan, _ := reg.Get("plan_route")
	plan.ExecuteRead = func(context.Context, *Deps, string, json.RawMessage) (any, error) {
		return map[string]any{"distance_m": 100}, nil
	}
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{Access: grantedAccess()}))
	for _, tc := range []struct{ name, args, outcome string }{
		{"plan_route", `{"waypoints":[[1,2],[3,4]],"profile":"test"}`, agent.OutcomeSucceeded},
		{"suggest_route_goal", `{"start":{"lat":1,"lng":2},"profile_key":"test"}`, agent.OutcomeBlocked},
	} {
		got, err := runtime.Execute(t.Context(), agent.ToolRuntimeRequest{
			UserID: "test", ToolName: tc.name, Args: json.RawMessage(tc.args),
		}, nil)
		if err != nil || !got.PreviewOnly || got.Outcome != tc.outcome {
			t.Errorf("%s: status = %+v, err = %v", tc.name, got.ResultStatus, err)
		}
	}
}

func TestToolSummaryIsShortFirstSentence(t *testing.T) {
	reg := catalogTestRegistry()
	catalog := reg.Catalog(agent.ToolCatalogRequest{Profile: largeProfile, Access: agent.Assistant(), SQLEnabled: true, IsAdmin: true}, defaultRights(writeToolNames(reg)...), nil)
	for _, info := range catalog.Visible {
		words := strings.Fields(info.Summary)
		if len(words) < 4 || slices.Contains([]string{"incl.", "excl.", "e.g.", "i.e.", "etc."}, words[len(words)-1]) {
			t.Errorf("%s has an incomplete summary: %q", info.Name, info.Summary)
		}
		if n := utf8.RuneCountInString(info.Summary); n > toolSummaryMaxRunes {
			t.Errorf("%s summary has %d runes", info.Name, n)
		}
	}
	if got := toolSummary("Find gear. Returns IDs."); got != "Find gear." {
		t.Errorf("toolSummary = %q", got)
	}
}

// TestComponentWritesLoadTheComponentList checks that every write tool whose
// arguments require component ids loads gear_component_detail with it: the
// component list is the only tool that returns those ids.
func TestComponentWritesLoadTheComponentList(t *testing.T) {
	reg := catalogTestRegistry()
	checked := 0
	for _, name := range reg.Names() {
		tool, _ := reg.Get(name)
		if tool.Permission == PermissionRead {
			continue
		}
		var schema struct {
			Required []string `json:"required"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("%s: schema: %v", name, err)
		}
		if !slices.Contains(schema.Required, "component_id") && !slices.Contains(schema.Required, "component_ids") {
			continue
		}
		checked++
		if !slices.Contains(reg.RequiresClosure(name), "gear_component_detail") {
			t.Errorf("%s requires component ids but does not load gear_component_detail", name)
		}
	}
	if checked == 0 {
		t.Fatal("no write tool requires component ids")
	}
}
