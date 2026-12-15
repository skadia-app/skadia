package dataimport

import (
	"slices"
	"testing"
)

func TestActivityTagsTableSpecCompositeKey(t *testing.T) {
	spec := findSpecByName("activity_tags")
	if spec.Name != "activity_tags" {
		t.Fatalf("activity_tags spec not found")
	}
	if spec.Phase != 6 {
		t.Fatalf("activity_tags Phase = %d, want 6", spec.Phase)
	}
	if spec.PKField != "" {
		t.Fatalf("activity_tags PKField = %q, want empty (composite PK)", spec.PKField)
	}
	if spec.UserCol != "none" {
		t.Fatalf("activity_tags UserCol = %q, want \"none\"", spec.UserCol)
	}
	if !slices.Equal(spec.FKFields, []string{"activity_id", "tag_id"}) {
		t.Fatalf("activity_tags FKFields = %v, want [activity_id tag_id]", spec.FKFields)
	}
	if spec.Conflict != cmUpsert {
		t.Fatalf("activity_tags Conflict = %v, want cmUpsert", spec.Conflict)
	}
	if !slices.Equal(spec.ConflictKeys, []string{"activity_id", "tag_id"}) {
		t.Fatalf("activity_tags ConflictKeys = %v, want [activity_id tag_id]", spec.ConflictKeys)
	}
	if !nullDefaultColumns["activity_tags"]["assigned_by"] {
		t.Fatalf("activity_tags.assigned_by should fall back to default on explicit NULL")
	}
}
