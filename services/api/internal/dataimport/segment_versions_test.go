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

// An export from before segment_versions.reversed derives orientation from each
// version's track in version order; a newer export preserves explicit values.
func TestImportSegmentVersionReversed(t *testing.T) {
	ctx := t.Context()
	pool := testDB(t)

	forwardTrack := map[string]any{"type": "LineString", "coordinates": []any{[]any{8.0, 49.0}, []any{8.01, 49.01}, []any{8.02, 49.005}}}
	reverseTrack := map[string]any{"type": "LineString", "coordinates": []any{[]any{8.02, 49.005}, []any{8.01, 49.01}, []any{8.0, 49.0}}}
	lapForward := map[string]any{"type": "LineString", "coordinates": []any{[]any{8.0, 49.0}, []any{8.01, 49.0}, []any{8.01, 49.01}, []any{8.0, 49.0}}}
	lapReverse := map[string]any{"type": "LineString", "coordinates": []any{[]any{8.0, 49.0}, []any{8.01, 49.01}, []any{8.01, 49.0}, []any{8.0, 49.0}}}

	for name, tc := range map[string]struct {
		withColumn bool
		explicit   []bool
		wantLine   []bool
		wantLap    []bool
	}{
		"without the column": {
			withColumn: false,
			wantLine:   []bool{false, true, true, false},
			wantLap:    []bool{false, false},
		},
		"with the column": {
			withColumn: true,
			explicit:   []bool{false, false, true, true},
			wantLine:   []bool{false, false, true, true},
			wantLap:    []bool{false, false},
		},
	} {
		t.Run(name, func(t *testing.T) {
			userID, source := createTestUser(t, pool), uuid.NewString()
			lineSegID, lapSegID := uuid.NewString(), uuid.NewString()
			t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM segments WHERE created_by = $1`, userID) })

			tracks := []map[string]any{forwardTrack, reverseTrack, reverseTrack, forwardTrack}
			versions := make([]map[string]any, 0, 6)
			for i, tr := range tracks {
				row := map[string]any{
					"id":             uuid.NewString(),
					"segment_id":     lineSegID,
					"version_number": i + 1,
					"track":          tr,
					"valid_from":     "2025-06-01",
					"valid_from_at":  "2025-0" + string(rune('1'+i)) + "-01T00:00:00Z",
					"created_by":     source,
				}
				if tc.withColumn {
					row["reversed"] = tc.explicit[i]
				}
				versions = append(versions, row)
			}
			for i, tr := range []map[string]any{lapForward, lapReverse} {
				row := map[string]any{
					"id":             uuid.NewString(),
					"segment_id":     lapSegID,
					"version_number": i + 1,
					"track":          tr,
					"valid_from":     "2025-06-01",
					"valid_from_at":  "2025-0" + string(rune('1'+i)) + "-01T00:00:00Z",
					"created_by":     source,
				}
				if tc.withColumn {
					row["reversed"] = false
				}
				versions = append(versions, row)
			}

			svCols := []string{"id", "segment_id", "version_number", "track", "valid_from", "valid_from_at", "created_by"}
			if tc.withColumn {
				svCols = append(svCols, "reversed")
			}
			input := ImportInput{TargetUserID: userID, Source: openZipSource(t, buildExportZip(t, zipBuildOpts{
				sourceUserID: source,
				columns: map[string][]string{
					"segments":         {"id", "created_by", "name", "sport_group", "segment_type"},
					"segment_versions": svCols,
				},
				segments: []map[string]any{
					{"id": lineSegID, "created_by": source, "name": "imported-line", "sport_group": "bike", "segment_type": "standard"},
					{"id": lapSegID, "created_by": source, "name": "imported-lap", "sport_group": "bike", "segment_type": "lap"},
				},
				extraFiles: map[string][]byte{"data/segment_versions.json": mustMarshalJSON(t, versions)},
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

			check := func(segName string, want []bool) {
				t.Helper()
				rows, err := pool.Query(ctx, `
					SELECT sv.reversed
					FROM segment_versions sv
					JOIN segments s ON s.id = sv.segment_id
					WHERE s.created_by = $1 AND s.name = $2
					ORDER BY sv.version_number
				`, userID, segName)
				if err != nil {
					t.Fatalf("load %s versions: %v", segName, err)
				}
				defer rows.Close()
				var got []bool
				for rows.Next() {
					var v bool
					if err := rows.Scan(&v); err != nil {
						t.Fatal(err)
					}
					got = append(got, v)
				}
				if len(got) != len(want) {
					t.Fatalf("%s reversed = %v, want %v (errors %+v)", segName, got, want, result.Errors)
				}
				for i := range want {
					if got[i] != want[i] {
						t.Errorf("%s version %d reversed = %v, want %v", segName, i+1, got[i], want[i])
					}
				}
			}
			check("imported-line", tc.wantLine)
			check("imported-lap", tc.wantLap)
		})
	}
}
