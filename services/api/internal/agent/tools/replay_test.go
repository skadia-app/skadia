package tools

import (
	"slices"
	"testing"
)

// TestReplayNeverTools pins the tools whose results are never shown to the
// model again: they have call-specific rights or contain private drafts or credentials.
func TestReplayNeverTools(t *testing.T) {
	reg := NewRegistry()
	RegisterAll(reg)
	var never []string
	for _, name := range reg.Names() {
		tool, _ := reg.Get(name)
		if tool.Replay == ReplayNever {
			never = append(never, tool.Name)
		}
	}
	slices.Sort(never)
	want := []string{
		"describe_sql",
		"dry_run_rule",
		"get_gear_documents",
		"get_import_status",
		"list_automation_rules",
		"list_tags",
		"prepare_file_upload",
		"search_documents",
	}
	if !slices.Equal(never, want) {
		t.Fatalf("tools with ReplayNever = %v, want %v", never, want)
	}
}
