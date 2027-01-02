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
	for _, name := range reg.Names() {
		tool, _ := reg.Get(name)
		entry := tool.Rights
		if !entry.Declared() || (len(entry.Areas) > 0) == (len(entry.ByValue) > 0) {
			t.Errorf("tool %s needs exactly one form of rights, got %+v", name, entry)
			continue
		}
		if len(entry.ByValue) > 0 {
			checkRightsPerCall(t, tool)
			continue
		}
		for _, area := range entry.Areas {
			if area != agent.ScopePublic && area != agent.ScopeSQL && scopeKind(area) != agent.ScopeKindArea {
				t.Errorf("tool %s: %q is not an area", name, area)
			}
		}
		if (tool.Name == "run_sql" || tool.Name == "describe_sql") != slices.Equal(entry.Areas, []agent.ReadScope{agent.ScopeSQL}) {
			t.Errorf("tool %s: only free query tools need the sql right, got %v", name, entry.Areas)
		}
		public := slices.Contains(entry.Areas, agent.ScopePublic)
		if public && len(entry.Areas) != 1 {
			t.Errorf("tool %s is public and needs %v", name, entry.Areas)
		}
		// The service status carries only the caller's quota besides status values.
		if public && tool.IsUserOwned && name != "get_agent_service_status" {
			t.Errorf("tool %s reads the user's data but is public", name)
		}
		// The route to save was planned with the user's profiles.
		if tool.Permission != PermissionRead && (public || len(entry.Areas) != 1 && name != "save_planned_route") {
			t.Errorf("write tool %s: areas %v, want one data area", name, entry.Areas)
		}
	}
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
	rights := tool.Rights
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
