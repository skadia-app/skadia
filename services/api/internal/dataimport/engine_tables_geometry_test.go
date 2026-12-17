package dataimport

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"
)

// ---------------------------------------------------------------------------
// Test 12: TestGeometryRoundtrip
// ---------------------------------------------------------------------------

// TestGeometryRoundtrip verifies that a geometry column (user_privacy_zones.center)
// survives the export→import cycle: the GeoJSON emitted by ST_AsGeoJSON must
// equal the GeoJSON read back after import via ST_AsGeoJSON.
func TestGeometryRoundtrip(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	// Confirm the user_privacy_zones.center column is geometry.
	var hasCenter bool
	if err := pool.QueryRow(context.Background(), `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public'
			  AND table_name   = 'user_privacy_zones'
			  AND column_name  = 'center'
			  AND udt_name     = 'geometry'
		)
	`).Scan(&hasCenter); err != nil {
		t.Fatalf("check center column: %v", err)
	}
	if !hasCenter {
		t.Skip("user_privacy_zones.center geometry column not present")
	}

	zoneOldID := uuid.New().String()
	srcUser := uuid.New().String()

	// GeoJSON Point at a deterministic coordinate.
	geoPoint := map[string]any{
		"type":        "Point",
		"coordinates": []any{11.393, 47.265},
	}

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"user_privacy_zones": {"id", "user_id", "name", "center", "radius_m", "is_active", "zone_type"},
		},
		extraFiles: map[string][]byte{
			"data/user_privacy_zones.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":        zoneOldID,
					"user_id":   srcUser,
					"name":      "GeomZone",
					"center":    geoPoint,
					"radius_m":  200,
					"is_active": true,
					"zone_type": "home",
				},
			}),
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	_, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// Read back the geometry as GeoJSON and check that it is still a Point
	// at approximately the same coordinates.
	var geoJSONStr string
	if err := pool.QueryRow(context.Background(),
		"SELECT ST_AsGeoJSON(center) FROM user_privacy_zones WHERE user_id = $1 AND name = 'GeomZone'",
		userID,
	).Scan(&geoJSONStr); err != nil {
		t.Fatalf("ST_AsGeoJSON query: %v", err)
	}

	var got map[string]any
	if err := json.Unmarshal([]byte(geoJSONStr), &got); err != nil {
		t.Fatalf("parse returned GeoJSON: %v", err)
	}
	if got["type"] != "Point" {
		t.Errorf("geometry type: want Point, got %v", got["type"])
	}
	coords, ok := got["coordinates"].([]any)
	if !ok || len(coords) < 2 {
		t.Fatalf("geometry coordinates malformed: %v", got["coordinates"])
	}
	lon, _ := coords[0].(float64)
	lat, _ := coords[1].(float64)
	if lon < 11.392 || lon > 11.394 {
		t.Errorf("longitude: want ~11.393, got %v", lon)
	}
	if lat < 47.264 || lat > 47.266 {
		t.Errorf("latitude: want ~47.265, got %v", lat)
	}
}

func TestCourseVersionControlsImportRoundtripRemapsVersionRefs(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	srcUser := uuid.New().String()
	segmentOldID := uuid.New().String()
	versionOldID := uuid.New().String()
	controlOldIDs := []string{uuid.New().String(), uuid.New().String(), uuid.New().String(), uuid.New().String()}

	point := func(lon, lat float64) map[string]any {
		return map[string]any{
			"type":        "Point",
			"coordinates": []any{lon, lat},
		}
	}
	polygon := func(lon, lat float64) map[string]any {
		return map[string]any{
			"type": "Polygon",
			"coordinates": []any{[]any{
				[]any{lon, lat},
				[]any{lon + 0.01, lat},
				[]any{lon + 0.01, lat + 0.01},
				[]any{lon, lat + 0.01},
				[]any{lon, lat},
			}},
		}
	}
	multiPolygon := func(lon, lat float64) map[string]any {
		return map[string]any{
			"type": "MultiPolygon",
			"coordinates": []any{[]any{[]any{
				[]any{lon, lat},
				[]any{lon + 0.01, lat},
				[]any{lon + 0.01, lat + 0.01},
				[]any{lon, lat + 0.01},
				[]any{lon, lat},
			}}},
		}
	}

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID: srcUser,
		columns: map[string][]string{
			"segments": {
				"id", "created_by", "name", "sport_group", "segment_type", "course_kind", "visibility",
			},
			"segment_versions": {
				"id", "segment_id", "version_number", "track", "valid_from", "created_by",
				"matching_contract_key", "matching_contract_version", "validity_basis",
			},
			"course_version_controls": {
				"id", "segment_id", "segment_version_id", "sequence_index", "role", "primitive",
				"geometry_shape", "label", "geom", "hit_radius_m", "area_radius_m", "required",
			},
		},
		segments: []map[string]any{
			{
				"id":           segmentOldID,
				"created_by":   srcUser,
				"name":         "Checkpoint Import Course",
				"sport_group":  "generic",
				"segment_type": "standard",
				"course_kind":  "checkpoint_sequence",
				"visibility":   "private",
			},
		},
		extraFiles: map[string][]byte{
			"data/segment_versions.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":             versionOldID,
					"segment_id":     segmentOldID,
					"version_number": 1,
					"track": map[string]any{
						"type":        "LineString",
						"coordinates": []any{[]any{11.0, 47.0}, []any{11.1, 47.1}, []any{11.2, 47.2}},
					},
					"valid_from":                "2026-05-22",
					"created_by":                srcUser,
					"matching_contract_key":     "checkpoint_sequence_v1",
					"matching_contract_version": 1,
					"validity_basis":            "import_asserted",
				},
			}),
			"data/course_version_controls.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":                 controlOldIDs[0],
					"segment_id":         segmentOldID,
					"segment_version_id": versionOldID,
					"sequence_index":     0,
					"role":               "start",
					"primitive":          "point",
					"geometry_shape":     "point",
					"label":              "Start",
					"geom":               point(11.0, 47.0),
					"hit_radius_m":       25,
					"area_radius_m":      nil,
					"required":           true,
				},
				{
					"id":                 controlOldIDs[1],
					"segment_id":         segmentOldID,
					"segment_version_id": versionOldID,
					"sequence_index":     1,
					"role":               "checkpoint",
					"primitive":          "area",
					"geometry_shape":     "polygon",
					"label":              "Polygon Middle",
					"geom":               polygon(11.1, 47.1),
					"hit_radius_m":       nil,
					"area_radius_m":      nil,
					"required":           true,
				},
				{
					"id":                 controlOldIDs[2],
					"segment_id":         segmentOldID,
					"segment_version_id": versionOldID,
					"sequence_index":     2,
					"role":               "checkpoint",
					"primitive":          "area",
					"geometry_shape":     "multipolygon",
					"label":              "MultiPolygon Middle",
					"geom":               multiPolygon(11.15, 47.15),
					"hit_radius_m":       nil,
					"area_radius_m":      nil,
					"required":           true,
				},
				{
					"id":                 controlOldIDs[3],
					"segment_id":         segmentOldID,
					"segment_version_id": versionOldID,
					"sequence_index":     3,
					"role":               "finish",
					"primitive":          "point",
					"geometry_shape":     "point",
					"label":              "Finish",
					"geom":               point(11.2, 47.2),
					"hit_radius_m":       25,
					"area_radius_m":      nil,
					"required":           true,
				},
			}),
		},
	})
	src := openZipSource(t, zipPath)

	result, err := newEngine(pool).RunImport(context.Background(), ImportInput{Source: src, TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if len(result.Errors) > 0 {
		t.Fatalf("RunImport errors: %+v", result.Errors)
	}

	var count int
	var importedVersionID string
	if err := pool.QueryRow(context.Background(), `
		SELECT COUNT(*), c.segment_version_id::text
		FROM course_version_controls c
		JOIN segment_versions sv ON sv.id = c.segment_version_id AND sv.segment_id = c.segment_id
		JOIN segments s ON s.id = sv.segment_id
		WHERE s.created_by = $1
		  AND s.name = 'Checkpoint Import Course'
		  AND c.segment_id <> $2
		  AND c.segment_version_id <> $3
		  AND c.id <> ALL($4::uuid[])
		GROUP BY c.segment_version_id
	`, userID, segmentOldID, versionOldID, controlOldIDs).Scan(&count, &importedVersionID); err != nil {
		t.Fatalf("query imported controls: %v", err)
	}
	if count != 4 {
		t.Fatalf("imported controls = %d, want 4", count)
	}

	var sequences []int
	rows, err := pool.Query(context.Background(), `
		SELECT sequence_index, geometry_shape
		FROM course_version_controls
		WHERE segment_version_id = $1
		ORDER BY sequence_index
	`, importedVersionID)
	if err != nil {
		t.Fatalf("query sequence indexes: %v", err)
	}
	defer rows.Close()
	var shapes []string
	for rows.Next() {
		var sequence int
		var shape string
		if err := rows.Scan(&sequence, &shape); err != nil {
			t.Fatalf("scan sequence index: %v", err)
		}
		sequences = append(sequences, sequence)
		shapes = append(shapes, shape)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("sequence rows: %v", err)
	}
	if fmt.Sprint(sequences) != "[0 1 2 3]" {
		t.Fatalf("sequence indexes = %v, want [0 1 2 3]", sequences)
	}
	if fmt.Sprint(shapes) != "[point polygon multipolygon point]" {
		t.Fatalf("geometry shapes = %v, want [point polygon multipolygon point]", shapes)
	}
}
