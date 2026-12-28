package migrations_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

// Backfills per-version climb_type and terrain_type from segment_version_revisions
// or today's segment values (swapping uphill/downhill when reversed), preserves
// explicit eligibility values when defaults are dropped, keeps rollback_retired
// inserts from closing active windows, and cleanly rolls down and up.
func TestMigration_SegmentVersionProfileAndImportDefaults_BackfillAndTrigger(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "segment_version_profile_and_import_defaults")
	// The historical replay suite removes the generated account views.
	// Exercise this rollback with the views and their dependencies installed.
	ctx := t.Context()
	db, err := database.New(ctx, testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := migrate.Run(ctx, db.Pool); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	recordingsViewExec(t, tx, down)
	recordingsViewExec(t, tx, "SELECT id FROM skadia_account.segment_versions LIMIT 0")
	user := recordingsViewUser(t, tx)

	createSegment := func(name, segType string, climbType, terrainType *string, elevKind string, allowedPredicates *string) string {
		t.Helper()
		var id string
		if err := tx.QueryRow(t.Context(), `
			INSERT INTO segments (created_by, name, sport_group, segment_type, climb_type, terrain_type, elevation_kind, allowed_predicates)
			VALUES ($1, $2, 'bike', $3, $4, $5, $6, $7::jsonb)
			RETURNING id::text
		`, user, name, segType, climbType, terrainType, elevKind, allowedPredicates).Scan(&id); err != nil {
			t.Fatalf("insert segment %s: %v", name, err)
		}
		return id
	}

	insertVersion := func(segID string, num int, wkt string, fromAt *time.Time, basis string) string {
		t.Helper()
		var id string
		if err := tx.QueryRow(t.Context(), `
			INSERT INTO segment_versions (segment_id, version_number, track, valid_from, valid_from_at, validity_basis, created_by)
			VALUES ($1, $2, ST_GeomFromText($3, 4326), CURRENT_DATE, $4, $5, $6)
			RETURNING id::text
		`, segID, num, wkt, fromAt, basis, user).Scan(&id); err != nil {
			t.Fatalf("insert version %d for %s: %v", num, segID, err)
		}
		return id
	}

	insertRevision := func(segID, op string, beforeClimb, beforeTerrain *string, beforeIDs, afterIDs []string) {
		t.Helper()
		mkVersions := func(ids []string) []map[string]any {
			out := make([]map[string]any, 0, len(ids))
			for i, id := range ids {
				out = append(out, map[string]any{"id": id, "version_number": i + 1})
			}
			return out
		}
		segSnap := map[string]any{"id": segID}
		if beforeClimb != nil {
			segSnap["climb_type"] = *beforeClimb
		}
		if beforeTerrain != nil {
			segSnap["terrain_type"] = *beforeTerrain
		}
		beforeJSON, err := json.Marshal(map[string]any{"segment_id": segID, "segment": segSnap, "versions": mkVersions(beforeIDs)})
		if err != nil {
			t.Fatal(err)
		}
		afterJSON, err := json.Marshal(map[string]any{"segment_id": segID, "segment": map[string]any{"id": segID}, "versions": mkVersions(afterIDs)})
		if err != nil {
			t.Fatal(err)
		}
		recordingsViewExec(t, tx, `
			INSERT INTO segment_version_revisions (
				id, segment_id, actor_user_id, operation,
				before_snapshot, after_snapshot, before_snapshot_sha256, after_snapshot_sha256
			)
			VALUES ($1, $2, $3, $4, $5::jsonb, $6::jsonb, 'before-sha', 'after-sha')
		`, uuid.NewString(), segID, user, op, string(beforeJSON), string(afterJSON))
	}

	lineFwd := "LINESTRING(8.0 49.0, 8.01 49.01, 8.02 49.005)"
	lineRev := "LINESTRING(8.02 49.005, 8.01 49.01, 8.0 49.0)"
	t1 := time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC)
	t2 := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)

	// 1. Single-version segment
	singleSeg := createSegment("single", "trail", new("bergauf"), new("trail"), "uphill", nil)
	singleV1 := insertVersion(singleSeg, 1, lineFwd, nil, "unknown_start")

	// 2. Multi-version segment with protocol revisions (plus a later validity_update revision that must be ignored)
	multiSeg := createSegment("multi", "standard", new("standard"), new("standard"), "flat", nil)
	multiV1 := insertVersion(multiSeg, 1, lineFwd, nil, "unknown_start")
	multiV2 := insertVersion(multiSeg, 2, lineFwd, &t1, "editor_asserted")
	multiV3 := insertVersion(multiSeg, 3, lineFwd, &t2, "editor_asserted")
	insertRevision(multiSeg, "manual_new_version", new("bergauf"), new("trail"), []string{multiV1}, []string{multiV1, multiV2})
	insertRevision(multiSeg, "validity_update", new("wrong_climb"), new("wrong_terrain"), []string{multiV1, multiV2}, []string{multiV1, multiV2})
	insertRevision(multiSeg, "manual_new_version", new("bergab"), new("standard"), []string{multiV1, multiV2}, []string{multiV1, multiV2, multiV3})

	// 3. Reversed segment without protocol (e.g. after import)
	revSeg := createSegment("reversed-no-rev", "standard", new("bergab"), new("standard"), "downhill", nil)
	revV1 := insertVersion(revSeg, 1, lineFwd, nil, "unknown_start")
	revV2 := insertVersion(revSeg, 2, lineRev, &t1, "editor_asserted")

	// 4. Lift segment
	liftSeg := createSegment("lift-single", "lift", new("bergfahrt"), new("lift"), "uphill", nil)
	liftV1 := insertVersion(liftSeg, 1, lineFwd, nil, "unknown_start")

	// 5. Route-derived segment (NULL terrain_type on segments) and multi-version route segment with NULL terrain in before_snapshot
	routeSeg := createSegment("route-null-terrain", "standard", new("standard"), nil, "hilly", nil)
	routeV1 := insertVersion(routeSeg, 1, lineFwd, nil, "unknown_start")

	routeMultiSeg := createSegment("route-multi", "trail", new("bergauf"), new("trail"), "uphill", nil)
	routeMultiV1 := insertVersion(routeMultiSeg, 1, lineFwd, nil, "unknown_start")
	routeMultiV2 := insertVersion(routeMultiSeg, 2, lineFwd, &t1, "editor_asserted")
	insertRevision(routeMultiSeg, "manual_new_version", nil, nil, []string{routeMultiV1}, []string{routeMultiV1, routeMultiV2})

	// 6. Type changed before migration: v1 normal -> v2 lift, WITH protocol
	toLiftWithRev := createSegment("to-lift-rev", "lift", new("bergfahrt"), new("lift"), "uphill", nil)
	toLiftWithRevV1 := insertVersion(toLiftWithRev, 1, lineFwd, nil, "unknown_start")
	toLiftWithRevV2 := insertVersion(toLiftWithRev, 2, lineFwd, &t1, "editor_asserted")
	insertRevision(toLiftWithRev, "manual_new_version", new("bergauf"), new("standard"), []string{toLiftWithRevV1}, []string{toLiftWithRevV1, toLiftWithRevV2})

	// 7. Type changed before migration: v1 normal -> v2 lift, WITHOUT protocol
	toLiftNoRev := createSegment("to-lift-no-rev", "lift", new("bergfahrt"), new("lift"), "uphill", nil)
	toLiftNoRevV1 := insertVersion(toLiftNoRev, 1, lineFwd, nil, "unknown_start")
	toLiftNoRevV2 := insertVersion(toLiftNoRev, 2, lineFwd, &t1, "editor_asserted")

	// A retired row between two valid versions must not supply the next snapshot.
	retiredSeg := createSegment("retired-middle", "standard", new("standard"), new("standard"), "flat", nil)
	first := insertVersion(retiredSeg, 1, lineFwd, nil, "unknown_start")
	retired := insertVersion(retiredSeg, 2, lineFwd, &t1, "editor_asserted")
	last := insertVersion(retiredSeg, 3, lineFwd, &t2, "editor_asserted")
	insertRevision(retiredSeg, "manual_new_version", new("bergab"), new("standard"), []string{first}, []string{first, retired})
	insertRevision(retiredSeg, "manual_new_version", new("bergauf"), new("trail"), []string{first}, []string{first, last})
	recordingsViewExec(t, tx, "UPDATE segment_versions SET validity_basis = 'rollback_retired' WHERE id = $1", retired)

	// Record timeline before migration so we prove the migration never alters it.
	type timelineRow struct {
		from  *time.Time
		until *time.Time
		basis string
	}
	readTimeline := func(versionID string) timelineRow {
		t.Helper()
		var r timelineRow
		if err := tx.QueryRow(t.Context(), `
			SELECT valid_from_at, valid_until_at, validity_basis
			FROM segment_versions WHERE id = $1
		`, versionID).Scan(&r.from, &r.until, &r.basis); err != nil {
			t.Fatal(err)
		}
		return r
	}
	retiredBefore := readTimeline(retired)
	multiV1Before := readTimeline(multiV1)
	multiV2Before := readTimeline(multiV2)

	recordingsViewExec(t, tx, `SET CONSTRAINTS ALL IMMEDIATE`)
	recordingsViewExec(t, tx, up)

	// Verify timeline stayed completely untouched.
	if got := readTimeline(multiV1); got.basis != multiV1Before.basis || !equalTimePtrs(got.from, multiV1Before.from) || !equalTimePtrs(got.until, multiV1Before.until) {
		t.Fatalf("multiV1 timeline changed: got %+v, want %+v", got, multiV1Before)
	}
	if got := readTimeline(multiV2); got.basis != multiV2Before.basis || !equalTimePtrs(got.from, multiV2Before.from) || !equalTimePtrs(got.until, multiV2Before.until) {
		t.Fatalf("multiV2 timeline changed: got %+v, want %+v", got, multiV2Before)
	}

	expectProfile := func(label, versionID, wantClimb, wantTerrain string) {
		t.Helper()
		var climb, terrain string
		if err := tx.QueryRow(t.Context(), `
			SELECT climb_type, terrain_type FROM segment_versions WHERE id = $1
		`, versionID).Scan(&climb, &terrain); err != nil {
			t.Fatalf("%s: load profile: %v", label, err)
		}
		if climb != wantClimb || terrain != wantTerrain {
			t.Errorf("%s: got (%q, %q), want (%q, %q)", label, climb, terrain, wantClimb, wantTerrain)
		}
	}

	if got := readTimeline(retired); got.basis != retiredBefore.basis || !equalTimePtrs(got.from, retiredBefore.from) || !equalTimePtrs(got.until, retiredBefore.until) {
		t.Fatalf("retired timeline changed: got %+v, want %+v", got, retiredBefore)
	}
	expectProfile("skips retired successor", first, "bergauf", "trail")
	expectProfile("retired fallback", retired, "standard", "standard")
	expectProfile("single v1", singleV1, "bergauf", "trail")
	expectProfile("multi v1 (from rev creating v2)", multiV1, "bergauf", "trail")
	expectProfile("multi v2 (from rev creating v3)", multiV2, "bergab", "standard")
	expectProfile("multi v3 (current)", multiV3, "standard", "standard")
	expectProfile("reversed no-rev v1 (swapped)", revV1, "bergauf", "standard")
	expectProfile("reversed no-rev v2 (current)", revV2, "bergab", "standard")
	expectProfile("lift v1", liftV1, "bergfahrt", "lift")
	expectProfile("route NULL terrain v1", routeV1, "standard", "standard")
	expectProfile("route multi v1 (NULL in before_snapshot -> standard)", routeMultiV1, "standard", "standard")
	expectProfile("route multi v2 (current)", routeMultiV2, "bergauf", "trail")
	expectProfile("to-lift with rev v1 (restored normal)", toLiftWithRevV1, "bergauf", "standard")
	expectProfile("to-lift with rev v2 (current lift)", toLiftWithRevV2, "bergfahrt", "lift")
	expectProfile("to-lift without rev v1 (fallback)", toLiftNoRevV1, "bergfahrt", "lift")
	expectProfile("to-lift without rev v2 (current lift)", toLiftNoRevV2, "bergfahrt", "lift")

	// Verify NOT NULL and dropped defaults on all snapshot columns.
	for _, col := range []string{
		"climb_type", "terrain_type",
		"eligibility_segment_type", "eligibility_sport_group",
		"eligibility_allowed_predicates_set", "eligibility_bidirectional",
		"eligibility_visibility", "eligibility_elevation_kind",
	} {
		var nullable string
		var def *string
		if err := tx.QueryRow(t.Context(), `
			SELECT is_nullable, column_default
			FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'segment_versions' AND column_name = $1
		`, col).Scan(&nullable, &def); err != nil {
			t.Fatalf("metadata %s: %v", col, err)
		}
		if nullable != "NO" || def != nil {
			t.Errorf("column %s metadata = (nullable=%s, default=%v), want (NO, <nil>)", col, nullable, def)
		}
	}

	// Old process INSERT (omits climb_type, terrain_type, eligibility_*) fills from segment.
	oldProcV2 := insertVersion(routeSeg, 2, lineFwd, &t1, "editor_asserted")
	expectProfile("old process insert on NULL-terrain route segment", oldProcV2, "standard", "standard")

	// Explicit unrestricted v1 (eligibility_allowed_predicates=NULL, set=false)
	// inserted onto a segment with restricted allowed_predicates keeps unrestricted.
	restrictedSeg := createSegment("restricted", "standard", new("bergauf"), new("standard"), "uphill", new(`[{"sport":"cycling"}]`))
	var importedV1 string
	if err := tx.QueryRow(t.Context(), `
		INSERT INTO segment_versions (
			segment_id, version_number, track, valid_from, valid_from_at, valid_until_at, validity_basis, created_by,
			eligibility_segment_type, eligibility_sport_group,
			eligibility_allowed_predicates, eligibility_allowed_predicates_set,
			eligibility_bidirectional, eligibility_visibility, eligibility_elevation_kind,
			climb_type, terrain_type
		)
		VALUES (
			$1, 1, ST_GeomFromText($2, 4326), CURRENT_DATE, NULL, $3, 'unknown_start', $4,
			'standard', 'generic', NULL, false, true, 'public', 'flat',
			'standard', 'standard'
		)
		RETURNING id::text
	`, restrictedSeg, lineFwd, t2, user).Scan(&importedV1); err != nil {
		t.Fatalf("insert unrestricted v1: %v", err)
	}
	var gotPreds *string
	var gotPredSet bool
	var gotSegType, gotElev string
	if err := tx.QueryRow(t.Context(), `
		SELECT eligibility_allowed_predicates::text, eligibility_allowed_predicates_set,
		       eligibility_segment_type, eligibility_elevation_kind
		FROM segment_versions WHERE id = $1
	`, importedV1).Scan(&gotPreds, &gotPredSet, &gotSegType, &gotElev); err != nil {
		t.Fatal(err)
	}
	if gotPreds != nil || gotPredSet || gotSegType != "standard" || gotElev != "flat" {
		t.Fatalf("explicit v1 overwritten by segment: preds=%v set=%v type=%q elev=%q", gotPreds, gotPredSet, gotSegType, gotElev)
	}

	// Retired version insert does not close v1, and a later valid version does not close the retired row.
	retiredImportSeg := createSegment("retired-import", "standard", new("standard"), new("standard"), "flat", nil)
	impV1 := insertVersion(retiredImportSeg, 1, lineFwd, nil, "unknown_start")
	impV2Retired := insertVersion(retiredImportSeg, 2, lineFwd, &t1, "rollback_retired")
	if tl := readTimeline(impV1); tl.until != nil {
		t.Fatalf("retired v2 closed v1: valid_until_at = %v, want nil", tl.until)
	}
	_ = insertVersion(retiredImportSeg, 3, lineFwd, &t2, "editor_asserted")
	if tl := readTimeline(impV2Retired); tl.until != nil {
		t.Fatalf("valid v3 modified retired v2: valid_until_at = %v, want nil", tl.until)
	}
	if tl := readTimeline(impV1); tl.until == nil || !tl.until.Equal(t2) {
		t.Fatalf("valid v3 did not close v1 at t2: valid_until_at = %v, want %v", tl.until, t2)
	}

	// Down and up cleanly restores defaults and re-applies backfill.
	recordingsViewExec(t, tx, down)
	var restoredDef *string
	if err := tx.QueryRow(t.Context(), `
		SELECT column_default FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'segment_versions' AND column_name = 'eligibility_segment_type'
	`).Scan(&restoredDef); err != nil {
		t.Fatal(err)
	}
	if restoredDef == nil {
		t.Fatal("down migration did not restore default on eligibility_segment_type")
	}
	recordingsViewExec(t, tx, up)
	expectProfile("down+up to-lift with rev v1", toLiftWithRevV1, "bergauf", "standard")
	expectProfile("down+up reversed no-rev v1", revV1, "bergauf", "standard")
}

func equalTimePtrs(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
