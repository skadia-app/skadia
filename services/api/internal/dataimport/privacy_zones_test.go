package dataimport

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// Imported zones take precedence like zones created by hand, and an imported
// segment is private without a mark of the source account.
func TestImportedPrivacyZonesHideSegments(t *testing.T) {
	ctx := context.Background()
	pool := testDB(t)
	userID := createTestUser(t, pool)
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM segments WHERE created_by = $1`, userID) })
	existing := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		INSERT INTO segments (id, name, sport_group, segment_type, created_by, visibility)
		VALUES ($1, 'existing', 'running', 'standard', $2, 'public')`, existing, userID); err != nil {
		t.Fatalf("insert segment: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO segment_versions (segment_id, version_number, track, valid_from, created_by)
		VALUES ($1, 1, ST_GeomFromText('LINESTRING(8 49, 8.001 49.001)', 4326), CURRENT_DATE, $2)`, existing, userID); err != nil {
		t.Fatalf("insert segment version: %v", err)
	}

	source := uuid.NewString()
	input := ImportInput{TargetUserID: userID, Source: openZipSource(t, buildExportZip(t, zipBuildOpts{
		sourceUserID: source,
		columns: map[string][]string{
			"user_privacy_zones": {"id", "user_id", "name", "center", "radius_m", "is_active", "zone_type"},
			"segments":           {"id", "created_by", "name", "sport_group", "segment_type", "visibility", "zone_hidden_at"},
		},
		segments: []map[string]any{{
			"id": uuid.NewString(), "created_by": source, "name": "imported", "sport_group": "running", "segment_type": "standard",
			"visibility": "private", "zone_hidden_at": "2025-06-01T12:00:00Z",
		}},
		extraFiles: map[string][]byte{
			"data/user_privacy_zones.json": mustMarshalJSON(t, []map[string]any{{
				"id": uuid.NewString(), "user_id": source, "name": "Zone", "center": map[string]any{"type": "Point", "coordinates": []any{8.0, 49.0}},
				"radius_m": 50, "is_active": true, "zone_type": "circle",
			}}),
		},
	}))}
	schemaMap, err := introspectAllTables(ctx, pool)
	if err != nil {
		t.Fatalf("introspect: %v", err)
	}
	result := &ImportResult{UserID: userID}
	idMap := NewIDMap(source, userID)
	var deferred []deferredFK
	for _, table := range []string{"user_privacy_zones", "segments"} {
		spec := findSpec(table, allTables())
		if err := newEngine(pool).runSingleTXPhase(ctx, spec.Phase, []tableSpec{spec}, input, idMap, schemaMap, 302, result, &deferred); err != nil {
			t.Fatalf("import %s: %v", table, err)
		}
	}
	if result.EntitiesImported != 2 || len(result.Errors) > 0 {
		t.Fatalf("imported %d, errors %+v, want a zone and a segment", result.EntitiesImported, result.Errors)
	}
	for name, wantMark := range map[string]bool{"existing": true, "imported": false} {
		var visibility string
		var marked bool
		if err := pool.QueryRow(ctx, `SELECT visibility, zone_hidden_at IS NOT NULL FROM segments WHERE created_by = $1 AND name = $2`,
			userID, name).Scan(&visibility, &marked); err != nil {
			t.Fatalf("load %s segment: %v", name, err)
		}
		if visibility != "private" || marked != wantMark {
			t.Errorf("%s segment is %s (marked %t), want private and marked %t", name, visibility, marked, wantMark)
		}
	}
}
