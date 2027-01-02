package tools

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

func TestWriteToolImpactContract(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	for _, name := range reg.Names() {
		tool, _ := reg.Get(name)
		if tool.Permission == PermissionRead {
			if tool.Impact.Classified() || tool.Impact.Broad || tool.Impact.CountObjects != nil {
				t.Errorf("read tool %s must not declare an impact", name)
			}
			continue
		}
		if tool.Impact.Objects == ObjectsDynamic && tool.Impact.CountObjects == nil {
			t.Errorf("write tool %s has dynamic objects without CountObjects", name)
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
		{"bulk_tag_activities", `{"selection_ref":"s1:1","tag_name":"Sample","mode":"add"}`, objectCount{}},
		{"bulk_tag_activities", `{"tag_id":"` + c + `","tag_name":"Sample","mode":"add","activity_ids":["` + a + `"]}`, objectCount{n: 1, known: true}},
		{"bulk_tag_activities", `{"tag_id":"` + c + `","tag_name":"Sample","mode":"remove","activity_ids":["` + a + `","` + b + `"]}`, objectCount{n: 2, known: true}},
		{"batch_set_activity_gear", `{"gear_id":"` + c + `","role_key":"primary","activity_ids":["` + a + `","` + b + `"]}`, objectCount{n: 2, known: true}},
		{"batch_set_activity_gear", `{"gear_id":"` + c + `","role_key":"primary","selection_ref":"s1:1"}`, objectCount{}},
		{"create_gear", `{"name":"Sample bike","gear_type":"bike"}`, objectCount{n: 1, known: true}},
		{"create_gear", `{"name":"Sample bike","gear_type":"bike","components":[{"name":"Chain A","type":"chain"},{"name":"Tire B","type":"tire"}]}`, objectCount{n: 3, known: true}},
		{"create_chain_rotation", `{"gear_id":"` + c + `","name":"Rotation","component_ids":["` + a + `","` + b + `"]}`, objectCount{n: 3, known: true}},
		{"mount_workshop_parts", `{"mounts":[{"part_id":"` + a + `"},{"part_id":"` + b + `"}]}`, objectCount{n: 2, known: true}},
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
