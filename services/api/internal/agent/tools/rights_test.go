package tools

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

func scopeKind(id agent.ReadScope) agent.ReadScopeKind {
	for _, scope := range agent.ReadScopes() {
		if scope.ID == id {
			return scope.Kind
		}
	}
	return ""
}

func TestEveryToolDeclaresRights(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	reads, writes := map[agent.ReadScope]int{}, map[agent.ReadScope]int{}
	perCall, nReads := 0, 0
	for _, name := range reg.Names() {
		tool, _ := reg.Get(name)
		entry, ok := toolRights[name]
		if !ok || !entry.Declared() || (len(entry.Areas) > 0) == (len(entry.ByValue) > 0) {
			t.Errorf("tool %s needs exactly one form of rights, got %+v", name, entry)
			continue
		}
		if tool.ExternalRead != nil {
			t.Errorf("tool %s sets ExternalRead, which the gateway does not support", name)
		}
		if len(entry.ByValue) > 0 {
			perCall++
			nReads++
			checkRightsPerCall(t, tool)
			continue
		}
		for _, area := range entry.Areas {
			if area != agent.ScopePublic && area != agent.ScopeSQL && scopeKind(area) != agent.ScopeKindArea {
				t.Errorf("tool %s: %q is not an area", name, area)
			}
		}
		if (tool.Name == "run_sql") != slices.Equal(entry.Areas, []agent.ReadScope{agent.ScopeSQL}) {
			t.Errorf("tool %s: only run_sql needs the sql right, got %v", name, entry.Areas)
		}
		public := slices.Contains(entry.Areas, agent.ScopePublic)
		if public && len(entry.Areas) != 1 {
			t.Errorf("tool %s is public and needs %v", name, entry.Areas)
		}
		// The service status carries only the caller's quota besides status values.
		if public && tool.IsUserOwned && name != "get_agent_service_status" {
			t.Errorf("tool %s reads the user's data but is public", name)
		}
		if tool.Permission == PermissionRead {
			nReads++
			reads[entry.Areas[0]]++
			continue
		}
		writes[entry.Areas[0]]++
		// The route to save was planned with the user's profiles.
		if public || len(entry.Areas) != 1 && name != "save_planned_route" {
			t.Errorf("write tool %s: areas %v, want one data area", name, entry.Areas)
		}
	}
	for name := range toolRights {
		if _, ok := reg.Get(name); !ok {
			t.Errorf("toolRights names unregistered tool %q", name)
		}
	}
	wantReads := map[agent.ReadScope]int{
		agent.ScopeActivities: 15, agent.ScopeHealth: 2, agent.ScopeGear: 8, agent.ScopeDocuments: 2, agent.ScopePhotos: 1,
		agent.ScopePlanning: 5, agent.ScopeRoutes: 2, agent.ScopeTags: 3, agent.ScopeSQL: 1, agent.ScopePublic: 10,
	}
	wantWrites := map[agent.ReadScope]int{
		agent.ScopeActivities: 5, agent.ScopeGear: 10, agent.ScopeHealth: 1, agent.ScopeTags: 10, agent.ScopePlanning: 1, agent.ScopeRoutes: 1,
	}
	for name, sets := range map[string][2]map[agent.ReadScope]int{"read": {reads, wantReads}, "write": {writes, wantWrites}} {
		for _, area := range slices.Concat(scopeIDs(), []agent.ReadScope{agent.ScopePublic}) {
			if sets[0][area] != sets[1][area] {
				t.Errorf("%d %s tools in %s, want %d", sets[0][area], name, area, sets[1][area])
			}
		}
	}
	if perCall != 2 || nReads != 51 || len(reg.Names()) != 79 {
		t.Errorf("%d tools per call, %d reads, %d tools; want 2, 51, 79", perCall, nReads, len(reg.Names()))
	}
}

func scopeIDs() []agent.ReadScope {
	out := []agent.ReadScope{}
	for _, scope := range agent.ReadScopes() {
		out = append(out, scope.ID)
	}
	return out
}

// checkRightsPerCall checks that the deciding argument exists in the input
// schema, is required, and that every value of its enum has an area.
func checkRightsPerCall(t *testing.T, tool *Tool) {
	t.Helper()
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	rights := toolRights[tool.Name]
	enum := schema.Properties[rights.Property].Enum
	if len(enum) == 0 || !slices.Contains(schema.Required, rights.Property) {
		t.Fatalf("tool %s: %q is no required enum of the input schema", tool.Name, rights.Property)
	}
	for _, value := range enum {
		args, _ := json.Marshal(map[string]string{rights.Property: value})
		if areas, ok := tool.Rights.areasFor(args); !ok || len(areas) != 1 || scopeKind(areas[0]) != agent.ScopeKindArea {
			t.Errorf("tool %s: %s=%s has areas %v", tool.Name, rights.Property, value, areas)
		}
	}
	for value := range rights.ByValue {
		if !slices.Contains(enum, value) {
			t.Errorf("tool %s: %q is not a value of %s", tool.Name, value, rights.Property)
		}
	}
	if _, ok := tool.Rights.areasFor(json.RawMessage(`{}`)); ok {
		t.Errorf("tool %s: a call without %s has an area", tool.Name, rights.Property)
	}
}

func TestRequiredAreasFollowDependencies(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	for name, want := range map[string][]agent.ReadScope{
		"create_gear":                         {agent.ScopeGear},
		"batch_set_activity_gear":             {agent.ScopeActivities, agent.ScopeGear},
		"apply_automation_rule_retroactively": {agent.ScopeActivities, agent.ScopeTags},
		"create_routing_profile_variant":      {agent.ScopePlanning},
		"plan_route":                          {agent.ScopePlanning},
	} {
		if got := reg.RequiredAreas(name); !slices.Equal(got, want) {
			t.Errorf("%s needs %v, want %v", name, got, want)
		}
	}
	// The areas of a dependency must be known without its arguments.
	for _, name := range reg.Names() {
		for _, dep := range reg.RequiresClosure(name) {
			if tool, _ := reg.Get(dep); len(tool.Rights.ByValue) > 0 {
				t.Errorf("%s depends on %s, whose area is decided per call", name, dep)
			}
		}
	}
}
