package migrations_test

import "testing"

// Existing multi-version segments are backfilled in version order, new versions
// without an explicit reversed flag are derived by the trigger from the lines of
// the earlier versions, lap/checkpoint courses stay false, explicit values are
// preserved, and rolling down and up again reproduces the same orientation.
func TestMigration_SegmentVersionReversed_BackfillAndTrigger(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "segment_version_reversed")
	tx := recordingsViewTx(t)
	recordingsViewExec(t, tx, down)
	user := recordingsViewUser(t, tx)

	createSegment := func(segType, courseKind string) string {
		t.Helper()
		var id string
		if err := tx.QueryRow(t.Context(), `
			INSERT INTO segments (created_by, name, sport_group, segment_type, course_kind)
			VALUES ($1, 'Synthetic', 'bike', $2, $3)
			RETURNING id::text
		`, user, segType, courseKind).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	const insertVersion = `
		INSERT INTO segment_versions (segment_id, version_number, track, valid_from, valid_from_at, created_by, matching_contract_key)
		VALUES ($1, $2, ST_GeomFromText($3, 4326), CURRENT_DATE, make_date(2020 + $2, 1, 1), $4, $5)
	`
	const insertGeoJSON = `
		INSERT INTO segment_versions (segment_id, version_number, track, valid_from, valid_from_at, created_by)
		VALUES ($1, $2, ST_SetSRID(ST_GeomFromGeoJSON($3), 4326), CURRENT_DATE, make_date(2020 + $2, 1, 1), $4)
	`

	// Open line: v1 forward, v2 reversed, v3 reversed again, v4 same (way changed), v5 reversed, v6 extended
	openSeg := createSegment("standard", "line")
	openLine := "LINESTRING(8.0 49.0, 8.01 49.01, 8.02 49.005)"
	openRev := "LINESTRING(8.02 49.005, 8.01 49.01, 8.0 49.0)"
	openExt := "LINESTRING(8.02 49.005, 8.01 49.01, 8.0 49.0, 7.99 48.99)"
	for i, wkt := range []string{openLine, openRev, openLine, openLine, openRev, openExt} {
		recordingsViewExec(t, tx, insertVersion, openSeg, i+1, wkt, user, "course_gps_v1")
	}

	// Closed non-lap loop: v1 forward, v2 reversed, v3 reversed again
	closedSeg := createSegment("standard", "line")
	closedLine := "LINESTRING(8.0 49.0, 8.01 49.0, 8.01 49.01, 8.0 49.0)"
	closedRev := "LINESTRING(8.0 49.0, 8.01 49.01, 8.01 49.0, 8.0 49.0)"
	for i, wkt := range []string{closedLine, closedRev, closedLine} {
		recordingsViewExec(t, tx, insertVersion, closedSeg, i+1, wkt, user, "course_gps_v1")
	}

	// Exact out-and-back (symmetric line): reversing gives the same line -> stays false
	exactOutBackSeg := createSegment("standard", "line")
	exactOutBack := "LINESTRING(8.0 49.0, 8.01 49.01, 8.0 49.0)"
	for i := range 2 {
		recordingsViewExec(t, tx, insertVersion, exactOutBackSeg, i+1, exactOutBack, user, "course_gps_v1")
	}

	// Almost-exact out-and-back (slightly different return vertex): toggles on reverse
	almostOutBackSeg := createSegment("standard", "line")
	almostLine := "LINESTRING(8.0 49.0, 8.01 49.01, 8.02 49.02, 8.0101 49.01, 8.0 49.0)"
	almostRev := "LINESTRING(8.0 49.0, 8.0101 49.01, 8.02 49.02, 8.01 49.01, 8.0 49.0)"
	for i, wkt := range []string{almostLine, almostRev} {
		recordingsViewExec(t, tx, insertVersion, almostOutBackSeg, i+1, wkt, user, "course_gps_v1")
	}

	// v3 reverses v1, although v2 with another line lies between them
	betweenSeg := createSegment("standard", "line")
	for i, wkt := range []string{openLine, openExt, openRev} {
		recordingsViewExec(t, tx, insertVersion, betweenSeg, i+1, wkt, user, "course_gps_v1")
	}

	// Single-version segment (no comparison needed)
	singleSeg := createSegment("standard", "line")
	recordingsViewExec(t, tx, insertVersion, singleSeg, 1, openLine, user, "course_gps_v1")

	// Lap and checkpoint courses: always false even if geometry is reversed
	lapSeg := createSegment("lap", "line")
	recordingsViewExec(t, tx, insertVersion, lapSeg, 1, closedLine, user, "course_gps_v1")
	recordingsViewExec(t, tx, insertVersion, lapSeg, 2, closedRev, user, "course_gps_v1")

	cpSeg := createSegment("standard", "checkpoint_sequence")
	recordingsViewExec(t, tx, insertVersion, cpSeg, 1, openLine, user, "checkpoint_sequence_v1")
	recordingsViewExec(t, tx, insertVersion, cpSeg, 2, openRev, user, "checkpoint_sequence_v1")

	recordingsViewExec(t, tx, `SET CONSTRAINTS ALL IMMEDIATE`)

	expect := func(step, segID string, want ...bool) {
		t.Helper()
		for i, wantVal := range want {
			var got bool
			if err := tx.QueryRow(t.Context(), `
				SELECT reversed FROM segment_versions WHERE segment_id = $1 AND version_number = $2
			`, segID, i+1).Scan(&got); err != nil {
				t.Fatalf("%s: read version %d: %v", step, i+1, err)
			}
			if got != wantVal {
				t.Errorf("%s: version %d reversed = %v, want %v", step, i+1, got, wantVal)
			}
		}
	}

	// Up: backfill existing data
	recordingsViewExec(t, tx, up)
	expect("backfill open", openSeg, false, true, false, false, true, true)
	expect("backfill closed", closedSeg, false, true, false)
	expect("backfill exact out-and-back", exactOutBackSeg, false, false)
	expect("backfill almost out-and-back", almostOutBackSeg, false, true)
	expect("backfill reversed across a version", betweenSeg, false, false, true)
	expect("backfill single", singleSeg, false)
	expect("backfill lap", lapSeg, false, false)
	expect("backfill checkpoint", cpSeg, false, false)

	// Column must be NOT NULL with no permanent default
	var isNullable string
	var colDefault *string
	if err := tx.QueryRow(t.Context(), `
		SELECT is_nullable, column_default
		FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'segment_versions' AND column_name = 'reversed'
	`).Scan(&isNullable, &colDefault); err != nil {
		t.Fatal(err)
	}
	if isNullable != "NO" || colDefault != nil {
		t.Fatalf("reversed column metadata = (nullable=%s, default=%v), want (NO, <nil>)", isNullable, colDefault)
	}

	// Trigger on INSERT without reversed (older process / GeoJSON round-trip)
	geoSeg := createSegment("standard", "line")
	var geoV1, geoV2 string
	if err := tx.QueryRow(t.Context(), `
		SELECT ST_AsGeoJSON(ST_GeomFromText($1, 4326)),
		       ST_AsGeoJSON(ST_Reverse(ST_GeomFromText($1, 4326)))
	`, openLine).Scan(&geoV1, &geoV2); err != nil {
		t.Fatal(err)
	}
	recordingsViewExec(t, tx, insertGeoJSON, geoSeg, 1, geoV1, user)
	recordingsViewExec(t, tx, insertGeoJSON, geoSeg, 2, geoV2, user)
	recordingsViewExec(t, tx, insertGeoJSON, geoSeg, 3, geoV2, user)
	recordingsViewExec(t, tx, insertGeoJSON, geoSeg, 4, geoV1, user)
	// Explicit reversed value is kept verbatim by the trigger
	recordingsViewExec(t, tx, `
		INSERT INTO segment_versions (segment_id, version_number, track, valid_from, valid_from_at, created_by, reversed)
		VALUES ($1, 5, ST_SetSRID(ST_GeomFromGeoJSON($2), 4326), CURRENT_DATE, '2025-01-01', $3, true)
	`, geoSeg, geoV1, user)
	expect("trigger geojson + explicit", geoSeg, false, true, true, false, true)

	// Trigger keeps lap and checkpoint courses false when omitted
	recordingsViewExec(t, tx, insertVersion, lapSeg, 3, closedLine, user, "course_gps_v1")
	recordingsViewExec(t, tx, insertVersion, cpSeg, 3, openLine, user, "checkpoint_sequence_v1")
	expect("trigger lap", lapSeg, false, false, false)
	expect("trigger checkpoint", cpSeg, false, false, false)

	// Down and up again restores derived values from geometry cleanly
	recordingsViewExec(t, tx, down)
	recordingsViewExec(t, tx, up)
	expect("down+up open", openSeg, false, true, false, false, true, true)
	expect("down+up closed", closedSeg, false, true, false)
	expect("down+up exact out-and-back", exactOutBackSeg, false, false)
	expect("down+up almost out-and-back", almostOutBackSeg, false, true)
	expect("down+up lap", lapSeg, false, false, false)
	expect("down+up checkpoint", cpSeg, false, false, false)
}
