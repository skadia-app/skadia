package dataimport

import (
	"testing"

	"github.com/google/uuid"
)

// An export from before segment_versions.segment_type_meta gives every version
// the details of its segment; a newer one brings those of each version.
func TestImportSegmentVersionDetails(t *testing.T) {
	ctx := t.Context()
	pool := testDB(t)
	track := map[string]any{"type": "LineString", "coordinates": []any{[]any{8.0, 49.0}, []any{8.001, 49.001}}}
	for name, tc := range map[string]struct {
		columns []string
		want    string
	}{
		"without the column": {nil, `{"mtb_scale": "4"}`},
		"with the column":    {[]string{"segment_type_meta"}, `{"mtb_scale": "2"}`},
	} {
		t.Run(name, func(t *testing.T) {
			userID, source, segmentID := createTestUser(t, pool), uuid.NewString(), uuid.NewString()
			t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM segments WHERE created_by = $1`, userID) })
			version := map[string]any{"id": uuid.NewString(), "segment_id": segmentID, "version_number": 1, "track": track, "valid_from": "2025-06-01", "created_by": source}
			if tc.columns != nil {
				version["segment_type_meta"] = map[string]any{"mtb_scale": "2"}
			}
			input := ImportInput{TargetUserID: userID, Source: openZipSource(t, buildExportZip(t, zipBuildOpts{
				sourceUserID: source,
				columns: map[string][]string{
					"segments":         {"id", "created_by", "name", "sport_group", "segment_type", "segment_type_meta"},
					"segment_versions": append([]string{"id", "segment_id", "version_number", "track", "valid_from", "created_by"}, tc.columns...),
				},
				segments: []map[string]any{{
					"id": segmentID, "created_by": source, "name": "imported", "sport_group": "cycling", "segment_type": "trail",
					"segment_type_meta": map[string]any{"mtb_scale": "4"},
				}},
				extraFiles: map[string][]byte{"data/segment_versions.json": mustMarshalJSON(t, []map[string]any{version})},
			}))}
			schemaMap, err := introspectAllTables(ctx, pool)
			if err != nil {
				t.Fatalf("introspect: %v", err)
			}
			result := &ImportResult{UserID: userID}
			idMap := NewIDMap(source, userID)
			var deferred []deferredFK
			for _, table := range []string{"segments", "segment_versions"} {
				spec := findSpec(table, allTables())
				if err := newEngine(pool).runSingleTXPhase(ctx, spec.Phase, []tableSpec{spec}, input, idMap, schemaMap, 302, result, &deferred); err != nil {
					t.Fatalf("import %s: %v", table, err)
				}
			}
			var got string
			if err := pool.QueryRow(ctx, `SELECT sv.segment_type_meta::text FROM segment_versions sv JOIN segments s ON s.id = sv.segment_id
				WHERE s.created_by = $1`, userID).Scan(&got); err != nil {
				t.Fatalf("load version: %v (errors %+v)", err, result.Errors)
			}
			if got != tc.want {
				t.Errorf("version has %s, want %s", got, tc.want)
			}
		})
	}
}
