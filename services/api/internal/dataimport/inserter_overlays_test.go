package dataimport

import (
	"maps"
	"testing"
)

func TestPrepareTargetImportRowPreservesRestoreOverrides(t *testing.T) {
	idMap := NewIDMap("source-user", "restoring-user")
	idMap.Set("source-version", "restored-version")
	specs := make(map[string]tableSpec)
	for _, spec := range allTables() {
		specs[spec.Name] = spec
	}
	targetOwnerInput := map[string]any{
		"owner_user_id": "source-user", "lifecycle_owner_kind": "organization",
		"lifecycle_owner_ref": "old-organization", "created_by": "source-user",
		"visibility": "public", "access_scope_id": "source-scope",
	}
	targetOwnerWant := map[string]any{
		"owner_user_id": "restoring-user", "lifecycle_owner_kind": "user",
		"lifecycle_owner_ref": nil, "created_by": "restoring-user",
		"visibility": "private", "access_scope_id": nil,
	}
	for _, tc := range []struct {
		name  string
		table string
		input map[string]any
		want  map[string]any
	}{
		{
			name: "target place ownership", table: "target_places",
			input: maps.Clone(targetOwnerInput), want: targetOwnerWant,
		},
		{
			name: "target region ownership", table: "target_regions",
			input: maps.Clone(targetOwnerInput), want: targetOwnerWant,
		},
		{
			name: "target collection ownership", table: "target_collections",
			input: maps.Clone(targetOwnerInput), want: targetOwnerWant,
		},
		{
			name: "target collection membership", table: "target_collection_members",
			input: map[string]any{"added_by": "source-user"},
			want:  map[string]any{"added_by": "restoring-user"},
		},
		{
			name: "activity observation mapped version", table: "target_activity_observations",
			input: map[string]any{
				"visibility": "public", "access_scope_id": "source-scope",
				"visibility_snapshot": "public", "authorization_mode": "other",
				"source_match_id": "source-match", "source_effort_id": "source-effort",
				"source_effort_segment_version_id": "source-version",
			},
			want: map[string]any{
				"user_id": "restoring-user", "visibility": "private", "access_scope_id": nil,
				"visibility_snapshot": "private", "authorization_mode": "owner",
				"source_match_id": nil, "source_effort_id": nil,
				"source_effort_segment_version_id": "restored-version",
			},
		},
		{
			name: "activity observation missing version", table: "target_activity_observations",
			input: map[string]any{"source_effort_segment_version_id": "not-restored"},
			want: map[string]any{
				"user_id": "restoring-user", "visibility": "private", "access_scope_id": nil,
				"visibility_snapshot": "private", "authorization_mode": "owner",
				"source_match_id": nil, "source_effort_id": nil, "source_effort_segment_version_id": nil,
			},
		},
		{
			name: "target report visibility", table: "target_reports",
			input: map[string]any{"visibility": "public", "access_scope_id": "source-scope"},
			want:  map[string]any{"author_user_id": "restoring-user", "visibility": "private", "access_scope_id": nil},
		},
		{
			name: "target user content visibility", table: "target_user_content",
			input: map[string]any{"visibility": "public", "access_scope_id": "source-scope"},
			want:  map[string]any{"user_id": "restoring-user", "visibility": "private", "access_scope_id": nil},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := maps.Clone(tc.input)
			spec, ok := specs[tc.table]
			if !ok {
				t.Fatalf("unknown import table: %s", tc.table)
			}
			got := (&Engine{}).prepareRow(spec, tc.input, idMap, "restoring-user", nil, nil, nil)
			if !maps.Equal(got, tc.want) {
				t.Fatalf("prepared row = %#v, want %#v", got, tc.want)
			}
			if !maps.Equal(tc.input, original) {
				t.Fatalf("source row mutated: got %#v, want %#v", tc.input, original)
			}
		})
	}
}
