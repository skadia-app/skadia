package dataimport

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"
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

func TestRestoredTagIndexExactCaseFirstAndAmbiguousFallback(t *testing.T) {
	frostSysID := uuid.NewString()
	frostCustomID := uuid.NewString()
	coldSysID := uuid.NewString()

	idx := newRestoredTagIndex()
	idx.record("Frost", frostSysID, "Frost")
	idx.record("frost", frostCustomID, "frost")
	idx.record("Kälte", coldSysID, "Frost")

	// Exact case-sensitive resolution succeeds even when case variants coexist.
	if got, ok := idx.resolveTargetTagID("Frost"); !ok || got != frostSysID {
		t.Fatalf("resolveTargetTagID(\"Frost\") = (%q, %v), want (%q, true)", got, ok, frostSysID)
	}
	if got, ok := idx.resolveTargetTagID("frost"); !ok || got != frostCustomID {
		t.Fatalf("resolveTargetTagID(\"frost\") = (%q, %v), want (%q, true)", got, ok, frostCustomID)
	}
	// Ambiguous case variant that does not match an exact entry must NOT guess.
	if got, ok := idx.resolveTargetTagID("FROST"); ok || got != "" {
		t.Fatalf("resolveTargetTagID(\"FROST\") = (%q, %v), want (\"\", false)", got, ok)
	}

	// Unambiguous tag permits case-insensitive fallback.
	if got, ok := idx.resolveTargetTagID("Kälte"); !ok || got != coldSysID {
		t.Fatalf("resolveTargetTagID(\"Kälte\") = (%q, %v), want (%q, true)", got, ok, coldSysID)
	}
	if got, ok := idx.resolveTargetTagID("kälte"); !ok || got != coldSysID {
		t.Fatalf("resolveTargetTagID(\"kälte\") = (%q, %v), want (%q, true)", got, ok, coldSysID)
	}
	if got, ok := idx.resolveTargetTagID("  KÄLTE  "); !ok || got != coldSysID {
		t.Fatalf("resolveTargetTagID(\"  KÄLTE  \") = (%q, %v), want (%q, true)", got, ok, coldSysID)
	}
}

func TestRewriteActivityTagsPreservesCaseVariantsAndDeduplicates(t *testing.T) {
	idx := newRestoredTagIndex()
	idx.record("Frost", uuid.NewString(), "Frost")
	idx.record("frost", uuid.NewString(), "frost (Import)")
	idx.record("Kälte", uuid.NewString(), "Frost")
	idx.record("Lift", uuid.NewString(), "Lift (Import)")

	row := map[string]any{
		"tags": []any{"Kälte", "Lift", "Frost", "frost", "FROST", "Morning"},
	}
	rewriteActivityTags(row, idx)

	got, ok := row["tags"].([]string)
	if !ok {
		t.Fatalf("expected rewritten tags as []string, got %T (%#v)", row["tags"], row["tags"])
	}
	want := []string{"Frost", "Lift (Import)", "frost (Import)", "FROST", "Morning"}
	if !slices.Equal(got, want) {
		t.Fatalf("rewritten tags = %v, want %v", got, want)
	}
}

func TestRewriteRuleTagConditionNamesExactCaseFirst(t *testing.T) {
	idx := newRestoredTagIndex()
	idx.record("Kälte", uuid.NewString(), "Frost")
	idx.record("Lift", uuid.NewString(), "Lift (Import)")
	idx.record("lift", uuid.NewString(), "lift")

	row := map[string]any{
		"conditions": []any{
			map[string]any{"field": "has_tag", "op": "eq", "value": "Kälte"},
			map[string]any{"field": "tags", "op": "contains", "value": "Lift"},
			map[string]any{"field": "has_tag", "op": "neq", "value": "lift"},
			map[string]any{"field": "has_tag", "op": "eq", "value": "LIFT"},
		},
		"condition_groups": []any{
			map[string]any{
				"logic": "and",
				"conditions": []any{
					map[string]any{"field": "tags", "op": "contains", "value": []any{"Lift", "lift", "kälte"}},
				},
			},
		},
		"branches": []any{
			map[string]any{
				"type": "if",
				"condition_groups": []any{
					map[string]any{
						"logic": "and",
						"conditions": []any{
							map[string]any{"field": "has_tag", "op": "eq", "value": "kälte"},
						},
					},
				},
				"actions": []any{},
			},
		},
	}

	put := func(key string, value any) {
		row[key] = value
	}
	if err := rewriteRuleTagConditionNames(context.Background(), nil, "", row, idx, put); err != nil {
		t.Fatalf("rewriteRuleTagConditionNames: %v", err)
	}

	conds := row["conditions"].([]any)
	if got := conds[0].(map[string]any)["value"]; got != "Frost" {
		t.Fatalf("conditions[0] value = %v, want Frost", got)
	}
	if got := conds[1].(map[string]any)["value"]; got != "Lift (Import)" {
		t.Fatalf("conditions[1] value = %v, want Lift (Import)", got)
	}
	if got := conds[2].(map[string]any)["value"]; got != "lift" {
		t.Fatalf("conditions[2] value = %v, want lift", got)
	}
	// Ambiguous "LIFT" has both "Lift" and "lift" in the backup, so it must stay unchanged.
	if got := conds[3].(map[string]any)["value"]; got != "LIFT" {
		t.Fatalf("conditions[3] ambiguous value = %v, want LIFT", got)
	}

	groups := row["condition_groups"].([]any)
	groupConds := groups[0].(map[string]any)["conditions"].([]any)
	gotArr := groupConds[0].(map[string]any)["value"].([]any)
	wantArr := []any{"Lift (Import)", "lift", "Frost"}
	if !slices.Equal(gotArr, wantArr) {
		t.Fatalf("condition_groups[0] value = %v, want %v", gotArr, wantArr)
	}

	branches := row["branches"].([]any)
	brGroups := branches[0].(map[string]any)["condition_groups"].([]any)
	brConds := brGroups[0].(map[string]any)["conditions"].([]any)
	if got := brConds[0].(map[string]any)["value"]; got != "Frost" {
		t.Fatalf("branches[0] value = %v, want Frost", got)
	}
}

func TestRewriteActivityTagsOmitsVanishedMappedIDsAndPreservesUnmapped(t *testing.T) {
	keptID := uuid.NewString()
	vanishedID := uuid.NewString()

	idx := newRestoredTagIndex()
	idx.record("Kept", keptID, "KeptLive")
	idx.record("Vanished", vanishedID, "Vanished")
	// Simulate vanishedID being deleted after Phase 2 by removing it from the
	// fallback live-name table (analogous to missing DB row in resolveLiveTagNamesTx).
	delete(idx.fallbackNameByID, normalizeIDKey(vanishedID))

	row := map[string]any{
		"tags": []any{"Vanished", "Kept", "FreeformUnmapped"},
	}
	rewriteActivityTags(row, idx)

	got, ok := row["tags"].([]string)
	if !ok {
		t.Fatalf("expected rewritten tags as []string, got %T (%#v)", row["tags"], row["tags"])
	}
	want := []string{"KeptLive", "FreeformUnmapped"}
	if !slices.Equal(got, want) {
		t.Fatalf("rewritten tags = %v, want %v", got, want)
	}

	allVanishedRow := map[string]any{
		"tags": []any{"Vanished"},
	}
	rewriteActivityTags(allVanishedRow, idx)
	gotEmpty, ok := allVanishedRow["tags"].([]string)
	if !ok {
		t.Fatalf("expected empty []string for all-vanished tags, got %T (%#v)", allVanishedRow["tags"], allVanishedRow["tags"])
	}
	if len(gotEmpty) != 0 {
		t.Fatalf("all-vanished tags = %v, want []", gotEmpty)
	}
}
