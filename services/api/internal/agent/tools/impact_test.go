package tools

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

// impactClass is the single row of the impact table a write tool belongs to.
type impactClass string

const (
	impactClassDestructive impactClass = "destructive"
	impactClassBroad       impactClass = "broad"
	impactClassMultiple    impactClass = "multiple"
	impactClassSingle      impactClass = "single"
)

// classOf returns the impact row of a tool's static declaration.
// Destructive wins over Broad, Broad over the object scope. An unclassified
// impact returns "".
func classOf(tool *Tool) impactClass {
	switch {
	case !tool.Impact.Classified():
		return ""
	case tool.Permission == PermissionWriteDestructive:
		return impactClassDestructive
	case tool.Impact.Broad:
		return impactClassBroad
	case tool.Impact.Objects == ObjectsOne:
		return impactClassSingle
	default:
		return impactClassMultiple
	}
}

// impactTable is the reviewed impact classification of every write tool. A
// new write tool fails TestWriteToolImpactContract until it is added to
// exactly one row here and to toolImpacts.
var impactTable = map[impactClass][]string{
	impactClassDestructive: {"delete_tag", "delete_automation_rule", "merge_tags"},
	impactClassBroad: {
		"create_automation_rule", "update_automation_rule", "enable_automation_rule",
		"apply_automation_rule_retroactively", "update_gear_default_predicates",
		"start_recompute_activities",
	},
	impactClassMultiple: {"bulk_tag_activities", "batch_set_activity_gear", "create_gear", "create_chain_rotation"},
	impactClassSingle: {
		"update_gear_metadata", "retire_gear", "set_activity_gear",
		"update_activity_metadata", "rename_activity", "tag_activity",
		"record_health_metric", "create_tag", "update_tag",
		"disable_automation_rule", "add_gear_component",
		"update_gear_component_status", "record_gear_service_event",
		"create_routing_profile_variant", "save_planned_route",
	},
}

func TestWriteToolImpactContract(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)

	rowOf := map[string]impactClass{}
	for class, names := range impactTable {
		for _, name := range names {
			if prev, dup := rowOf[name]; dup {
				t.Errorf("%s appears in impact rows %q and %q", name, prev, class)
			}
			rowOf[name] = class
		}
	}

	writes := 0
	for _, name := range reg.Names() {
		tool, _ := reg.Get(name)
		if tool.Permission == PermissionRead {
			if tool.Impact.Classified() || tool.Impact.Broad || tool.Impact.CountObjects != nil {
				t.Errorf("read tool %s must not declare an impact", name)
			}
			continue
		}
		writes++
		if !tool.Impact.Classified() {
			t.Errorf("write tool %s has no impact classification", name)
			continue
		}
		want, ok := rowOf[name]
		if !ok {
			t.Errorf("write tool %s is missing from the impact table", name)
			continue
		}
		if got := classOf(tool); got != want {
			t.Errorf("write tool %s impact class = %q, table row %q", name, got, want)
		}
		if tool.Impact.Objects == ObjectsDynamic && tool.Impact.CountObjects == nil {
			t.Errorf("write tool %s has dynamic objects without CountObjects", name)
		}
	}
	if writes != len(rowOf) {
		t.Errorf("registry has %d write tools, impact table lists %d", writes, len(rowOf))
	}
	for name := range rowOf {
		if tool, ok := reg.Get(name); !ok || tool.Permission == PermissionRead {
			t.Errorf("impact table names %s, which is not a registered write tool", name)
		}
	}
	for name := range toolImpacts {
		if _, ok := rowOf[name]; !ok {
			t.Errorf("toolImpacts names %s, which is not in the impact table", name)
		}
	}
}

func TestWriteImpactForObjects(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	get := func(name string) *Tool {
		t.Helper()
		tool, ok := reg.Get(name)
		if !ok {
			t.Fatalf("tool %s not registered", name)
		}
		return tool
	}
	const a, b, c = "00000000-0000-4000-8000-00000000000a", "00000000-0000-4000-8000-00000000000b", "00000000-0000-4000-8000-00000000000c"

	cases := []struct {
		tool string
		args string
		want objectCount
	}{
		{"rename_activity", `{"activity_id":"` + a + `","title":"Morning loop"}`, objectCount{n: 1, known: true}},
		{"delete_tag", `{"tag_id":"` + a + `"}`, objectCount{n: 1, known: true}},
		{"merge_tags", `{"source_tag_id":"` + a + `","target_tag_id":"` + b + `"}`, objectCount{}},
		{"apply_automation_rule_retroactively", `{"rule_id":"` + a + `"}`, objectCount{}},
		{"bulk_tag_activities", `{"tag_name":"Sample","mode":"add","selection":{"days":7}}`, objectCount{}},
		{"bulk_tag_activities", `{"tag_name":"Sample","mode":"add","prepared":true,"prepared_tag_id":"` + c + `","prepared_activity_ids":["` + a + `"]}`, objectCount{n: 1, known: true}},
		{"bulk_tag_activities", `{"tag_name":"Sample","mode":"remove","prepared":true,"prepared_tag_id":"` + c + `","prepared_activity_ids":["` + a + `","` + b + `"]}`, objectCount{n: 2, known: true}},
		{"batch_set_activity_gear", `{"gear_id":"` + c + `","role_key":"primary","activity_ids":["` + a + `","` + a + `","` + b + `"]}`, objectCount{n: 2, known: true}},
		{"batch_set_activity_gear", `{"gear_id":"` + c + `","role_key":"primary","selection":{"days":30}}`, objectCount{}},
		{"create_gear", `{"name":"Sample bike","gear_type":"bike"}`, objectCount{n: 1, known: true}},
		{"create_gear", `{"name":"Sample bike","gear_type":"bike","components":[{"name":"Chain A","type":"chain"},{"name":"Tire B","type":"tire"}]}`, objectCount{n: 3, known: true}},
		{"create_chain_rotation", `{"gear_id":"` + c + `","name":"Rotation","component_ids":["` + a + `","` + b + `"]}`, objectCount{n: 3, known: true}},
		{"start_recompute_activities", `{"activity_ids":["` + a + `","` + b + `"]}`, objectCount{n: 2, known: true}},
		{"start_recompute_activities", `not json`, objectCount{}},
	}
	for _, tc := range cases {
		impact := get(tc.tool).WriteImpactFor(json.RawMessage(tc.args))
		if got := (objectCount{n: impact.Objects, known: impact.ObjectsKnown}); got != tc.want {
			t.Errorf("%s %s: objects = %+v, want %+v", tc.tool, tc.args, got, tc.want)
		}
	}
}

func TestWriteImpactForBroad(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	for _, tc := range []struct {
		tool string
		args string
		want bool
	}{
		{"rename_activity", `{"activity_id":"a1","title":"Loop"}`, false},
		{"create_automation_rule", `{}`, true},
		{"update_gear_default_predicates", `{}`, true},
		{"create_gear", `{"name":"Sample bike","gear_type":"bike"}`, false},
		{"create_gear", `{"name":"Sample bike","gear_type":"bike","applicable_sport_predicates":[]}`, false},
		{"create_gear", `{"name":"Sample bike","gear_type":"bike","applicable_sport_predicates":null}`, false},
		{"create_gear", `{"name":"Sample bike","gear_type":"bike","applicable_sport_predicates":[{"sport_type":"cycling"}]}`, true},
		{"create_gear", `not json`, true},
	} {
		tool, _ := reg.Get(tc.tool)
		if got := tool.WriteImpactFor(json.RawMessage(tc.args)).Broad; got != tc.want {
			t.Errorf("%s %s: Broad = %v, want %v", tc.tool, tc.args, got, tc.want)
		}
	}
	// Every per-call widening fails closed on unreadable arguments and only
	// widens tools that are not broad already.
	for _, name := range reg.Names() {
		tool, _ := reg.Get(name)
		if tool.Impact.BroadWhen == nil {
			continue
		}
		if tool.Impact.Broad {
			t.Errorf("%s: BroadWhen on a tool that is always broad", name)
		}
		if !tool.Impact.BroadWhen(json.RawMessage(`not json`)) {
			t.Errorf("%s: BroadWhen does not fail closed on unreadable arguments", name)
		}
	}
}

// TestWriteImpactForFailsClosed: an unclassified or nil tool is destructive,
// broad and of unknown size, whatever its permission says.
func TestWriteImpactForFailsClosed(t *testing.T) {
	want := agent.WriteImpact{Destructive: true, Broad: true}
	if got := (&Tool{Name: "unclassified_write", Permission: PermissionWriteSafe}).WriteImpactFor(json.RawMessage(`{}`)); got != want {
		t.Fatalf("unclassified write impact = %+v, want %+v", got, want)
	}
	var nilTool *Tool
	if got := nilTool.WriteImpactFor(nil); got != want {
		t.Fatalf("nil tool impact = %+v, want %+v", got, want)
	}
	single := &Tool{Name: "single_write", Permission: PermissionWriteSafe, Impact: Impact{Objects: ObjectsOne}}
	if got := single.WriteImpactFor(json.RawMessage(`{}`)); got != (agent.WriteImpact{Objects: 1, ObjectsKnown: true}) {
		t.Fatalf("single write impact = %+v", got)
	}
}

// TestDeleteToolsAreDestructive: every registered write that deletes data
// carries the destructive permission, and its resolved impact is
// destructive.
func TestDeleteToolsAreDestructive(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	checked := 0
	for _, name := range reg.Names() {
		if !strings.HasPrefix(name, "delete_") && !strings.HasPrefix(name, "merge_") {
			continue
		}
		tool, _ := reg.Get(name)
		if tool.Permission == PermissionRead {
			continue
		}
		checked++
		if tool.Permission != PermissionWriteDestructive {
			t.Errorf("%s: permission %q, want %q", name, tool.Permission, PermissionWriteDestructive)
		}
		if !tool.WriteImpactFor(json.RawMessage(`{}`)).Destructive {
			t.Errorf("%s: resolved impact is not destructive", name)
		}
	}
	if checked == 0 {
		t.Fatal("no delete or merge write tool registered")
	}
	safe := &Tool{Name: "safe_write", Permission: PermissionWriteSafe, Impact: impactSingle}
	if safe.WriteImpactFor(json.RawMessage(`{}`)).Destructive {
		t.Fatal("a safe write resolves as destructive")
	}
}

// objectCount is a resolved object count in test tables.
type objectCount struct {
	n     int
	known bool
}
