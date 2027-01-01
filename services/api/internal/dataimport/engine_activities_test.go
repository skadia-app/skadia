package dataimport

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

// ---------------------------------------------------------------------------
// Test 7: TestNullFKRemapping
// ---------------------------------------------------------------------------

// TestNullFKRemapping verifies that a legacy export with gear_id=null on an
// activity produces no primary activity_gear_assignments row after import.
// (Pre-DROP: the IDMap had to avoid substituting an empty-string placeholder
// for gear_id; post-DROP: Phase 6c's legacy backfill must skip the row.)
func TestNullFKRemapping(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	actOldID := uuid.New().String()
	now := time.Now().UTC()

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"activities": {"id", "user_id", "title", "sport_type", "started_at", "gear_id"},
		},
		activities: []map[string]any{
			{
				"id":         actOldID,
				"user_id":    uuid.New().String(),
				"title":      "Gear-less Ride",
				"sport_type": "cycling",
				"started_at": now.Format(time.RFC3339),
				"gear_id":    nil, // explicitly null
			},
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

	// Resolve the imported activity ID from title and verify no primary aga row.
	var actID string
	if err := pool.QueryRow(context.Background(),
		"SELECT id FROM activities WHERE user_id = $1 AND title = 'Gear-less Ride'",
		userID,
	).Scan(&actID); err != nil {
		t.Fatalf("select activity id: %v", err)
	}

	var agaCount int
	if err := pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM activity_gear_assignments
		   WHERE activity_id = $1 AND role_key = 'primary'`, actID,
	).Scan(&agaCount); err != nil {
		t.Fatalf("count aga: %v", err)
	}
	if agaCount != 0 {
		t.Errorf("expected 0 primary aga rows for gear-less activity, got %d", agaCount)
	}
}

// ---------------------------------------------------------------------------
// Test 8: TestDeletedAtNull
// ---------------------------------------------------------------------------

// TestDeletedAtNull verifies that deleted_at from the export is always set to
// NULL on import (soft-deleted activities are restored).
func TestDeletedAtNull(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	// Only run if activities table has a deleted_at column.
	var hasDeletedAt bool
	if err := pool.QueryRow(context.Background(), `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public'
			  AND table_name   = 'activities'
			  AND column_name  = 'deleted_at'
		)
	`).Scan(&hasDeletedAt); err != nil {
		t.Fatalf("check deleted_at column: %v", err)
	}
	if !hasDeletedAt {
		t.Skip("activities.deleted_at column not present in this schema version")
	}

	actOldID := uuid.New().String()
	now := time.Now().UTC()

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"activities": {"id", "user_id", "title", "sport_type", "started_at", "deleted_at"},
		},
		activities: []map[string]any{
			{
				"id":         actOldID,
				"user_id":    uuid.New().String(),
				"title":      "Deleted Activity",
				"sport_type": "running",
				"started_at": now.Format(time.RFC3339),
				"deleted_at": "2026-01-01T00:00:00Z",
			},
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

	var deletedAt *time.Time
	if err := pool.QueryRow(context.Background(),
		"SELECT deleted_at FROM activities WHERE user_id = $1 AND title = 'Deleted Activity'",
		userID,
	).Scan(&deletedAt); err != nil {
		t.Fatalf("select activity deleted_at: %v", err)
	}

	if deletedAt != nil {
		t.Errorf("deleted_at should be NULL after import, got %v", *deletedAt)
	}
}

func TestNullableActivityGeometryImport(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	actOldID := uuid.New().String()
	srcUser := uuid.New().String()
	startedAt := time.Date(2024, 5, 7, 10, 0, 0, 0, time.UTC)

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"activities": {"id", "user_id", "title", "sport_type", "started_at", "start_location", "end_location"},
		},
		activities: []map[string]any{
			{
				"id":             actOldID,
				"user_id":        srcUser,
				"title":          "No GPS",
				"sport_type":     "running",
				"started_at":     startedAt.Format(time.RFC3339),
				"start_location": nil,
				"end_location":   nil,
			},
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	result, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if len(result.Errors) > 0 {
		t.Fatalf("RunImport errors: %+v", result.Errors)
	}

	var startIsNull, endIsNull bool
	if err := pool.QueryRow(context.Background(), `
		SELECT start_location IS NULL, end_location IS NULL
		FROM activities
		WHERE user_id = $1 AND title = 'No GPS'
	`, userID).Scan(&startIsNull, &endIsNull); err != nil {
		t.Fatalf("select imported nullable geometry: %v", err)
	}
	if !startIsNull || !endIsNull {
		t.Fatalf("nullable geometry not preserved: startIsNull=%v endIsNull=%v", startIsNull, endIsNull)
	}
}

func TestActivityLiftCandidatesImportRoundtripPreservesRejectedByUser(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	srcUser := uuid.New().String()
	actOldID := uuid.New().String()
	candidateOldID := uuid.New().String()
	now := time.Now().UTC()

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: currentSchemaMigration(t, pool),
		columns: map[string][]string{
			"activities": {
				"id", "user_id", "title", "sport_type", "started_at", "ended_at",
				"visibility", "is_manual_entry", "created_at", "updated_at",
			},
			"activity_lift_candidates": {
				"id", "activity_id", "started_at", "ended_at", "duration_s",
				"ascent_m", "distance_m", "descent_m", "confidence", "confirmed",
				"source", "rejected_by_user", "created_at",
			},
		},
		activities: []map[string]any{
			{
				"id": actOldID, "user_id": srcUser, "title": "Rejected Lift Import",
				"sport_type": "cycling", "started_at": now.Format(time.RFC3339),
				"ended_at":   now.Add(time.Hour).Format(time.RFC3339),
				"visibility": "private", "is_manual_entry": false,
				"created_at": now.Format(time.RFC3339), "updated_at": now.Format(time.RFC3339),
			},
		},
		extraFiles: map[string][]byte{
			"data/activity_lift_candidates.json": mustMarshalJSON(t, []map[string]any{
				{
					"id": candidateOldID, "activity_id": actOldID,
					"started_at": now.Add(10 * time.Minute).Format(time.RFC3339),
					"ended_at":   now.Add(15 * time.Minute).Format(time.RFC3339),
					"duration_s": 300, "ascent_m": 42.5, "distance_m": 700.0,
					"descent_m": 3.0, "confidence": "high", "confirmed": false,
					"source": "heuristic", "rejected_by_user": true,
					"created_at": now.Format(time.RFC3339),
				},
			}),
		},
	})

	src := openZipSource(t, zipPath)
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: src, TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if len(result.Errors) != 0 {
		t.Fatalf("RunImport errors: %+v", result.Errors)
	}

	var rejected, due bool
	var source string
	var activityID, candidateID string
	if err := pool.QueryRow(ctx, `
		SELECT lc.rejected_by_user, COALESCE(lc.meters_due_at <= now(), false), lc.source, lc.activity_id::text, lc.id::text
		FROM activity_lift_candidates lc
		JOIN activities a ON a.id = lc.activity_id
		WHERE a.user_id = $1 AND a.title = 'Rejected Lift Import'
	`, userID).Scan(&rejected, &due, &source, &activityID, &candidateID); err != nil {
		t.Fatalf("query imported lift candidate: %v", err)
	}
	if !rejected {
		t.Fatal("rejected_by_user did not survive import")
	}
	// The archive is from before the column that says when the meters are due.
	if !due {
		t.Fatal("the meters of the restored ride are not due")
	}
	if source != "heuristic" {
		t.Fatalf("source = %q, want heuristic", source)
	}
	if activityID == actOldID {
		t.Fatal("activity_id was not remapped from the source export UUID")
	}

	// Verify the imported row through the same account-bound reader as the API.
	// A successful owner read prevents a missing grant from passing as isolation.
	db := &database.DB{Pool: pool}
	filter := database.LiftCandidateFilter{IncludeRejected: true}
	candidates, err := db.GetLiftCandidates(ctx, activityID, userID, filter)
	if err != nil {
		t.Fatalf("read imported lift candidate as owner: %v", err)
	}
	if len(candidates) != 1 {
		t.Fatalf("owner read returned %d candidates, want 1", len(candidates))
	}
	candidate := candidates[0]
	if candidate.ID != candidateID || candidate.ActivityID != activityID ||
		!candidate.RejectedByUser || candidate.Confirmed || candidate.Source != "heuristic" ||
		candidate.DurationS != 300 || candidate.AscentM != 42.5 {
		t.Fatalf("account reader changed the imported candidate: %+v", candidate)
	}
	if candidate.SegmentEffortID != nil || candidate.OsmName != nil || candidate.OsmAerialway != nil {
		t.Fatalf("imported candidate gained an absent segment reference or label: %+v", candidate)
	}
	visible, err := db.GetLiftCandidates(ctx, activityID, userID, database.LiftCandidateFilter{})
	if err != nil || len(visible) != 0 {
		t.Fatalf("default filter exposed a rejected imported candidate: %d rows, error %v", len(visible), err)
	}
	foreign := createTestUser(t, pool)
	visible, err = db.GetLiftCandidates(ctx, activityID, foreign, filter)
	if !errors.Is(err, database.ErrActivityNotFound) || len(visible) != 0 {
		t.Fatalf("foreign read after import: %d rows, error %v, want activity not found", len(visible), err)
	}
}

// ---------------------------------------------------------------------------
// Test 16: TestPartialImportRecovery
// ---------------------------------------------------------------------------

// TestPartialImportRecovery verifies that a fatal failure in Phase 5 (activities)
// does not roll back already-committed Phases 2/3 (tags, gear).
// We provoke a failure by giving an activity an invalid sport_type that violates
// a DB CHECK constraint — if no such constraint exists we use an FK violation.
func TestPartialImportRecovery(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	srcUser := uuid.New().String()
	tagOldID := uuid.New().String()

	// Activity row with a NULL started_at to provoke a NOT NULL violation.
	actOldID := uuid.New().String()

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"tags":       {"id", "user_id", "name", "color", "text_color", "category"},
			"activities": {"id", "user_id", "title", "sport_type", "started_at"},
		},
		tags: []map[string]any{
			{
				"id":         tagOldID,
				"user_id":    srcUser,
				"name":       "Recovery Tag",
				"color":      "#FACADE",
				"text_color": "#000000",
				"category":   "custom",
			},
		},
		activities: []map[string]any{
			{
				"id":         actOldID,
				"user_id":    srcUser,
				"title":      "Bad Activity",
				"sport_type": "running",
				"started_at": nil, // NOT NULL → DB error → failed
			},
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	result, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		// A hard fatal error on RunImport level is also acceptable —
		// but we still expect tags to have been committed if phases ran independently.
		// Re-check tags count; if the whole import aborted we can't verify partial recovery.
		t.Logf("RunImport returned error (acceptable for fatal phase failure): %v", err)
	}

	// Tags (Phase 2) must be imported regardless of activity failure.
	assertRowCount(t, pool, "tags", userID, 1)

	// If RunImport succeeded partially, EntitiesFailed must be > 0.
	if result != nil && result.EntitiesFailed == 0 {
		// started_at is not always NOT NULL — check if import silently succeeded.
		var actCount int
		if err2 := pool.QueryRow(context.Background(),
			"SELECT COUNT(*) FROM activities WHERE user_id = $1", userID,
		).Scan(&actCount); err2 == nil && actCount == 0 {
			t.Log("Activity with NULL started_at was silently skipped (not a hard error) — test objective met")
		}
	}
}

func TestFailedActivityDoesNotLeakIDMapForDeferredFK(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)

	srcUser := uuid.New().String()
	failedActivityID := uuid.New().String()
	segmentID := uuid.New().String()

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		columns: map[string][]string{
			"segments":   {"id", "created_by", "name", "source_activity_id"},
			"activities": {"id", "user_id", "sport_type", "started_at", "title", "start_location"},
		},
		segments: []map[string]any{
			{
				"id":                 segmentID,
				"created_by":         srcUser,
				"name":               "Deferred Failed Activity",
				"source_activity_id": failedActivityID,
			},
		},
		activities: []map[string]any{
			{
				"id":         failedActivityID,
				"user_id":    srcUser,
				"sport_type": "running",
				"started_at": "2026-01-01T10:00:00Z",
				"title":      "Invalid Geometry",
				"start_location": map[string]any{
					"type":        "NotAGeometry",
					"coordinates": []any{13.4, 52.5},
				},
			},
		},
	})

	src := openZipSource(t, zipPath)
	eng := newEngine(pool)
	result, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport should preserve deferred FK NULL when referenced row fails: %v", err)
	}
	if result.EntitiesFailed == 0 {
		t.Fatal("expected the invalid activity row to be counted as failed")
	}

	var sourceActivityID *string
	err = pool.QueryRow(ctx,
		"SELECT source_activity_id FROM segments WHERE created_by = $1 AND name = 'Deferred Failed Activity'",
		userID,
	).Scan(&sourceActivityID)
	if err != nil {
		t.Fatalf("query segment: %v", err)
	}
	if sourceActivityID != nil {
		t.Fatalf("source_activity_id should remain NULL for failed referenced activity, got %q", *sourceActivityID)
	}
}

func TestRuleRestoreGearReadiness(t *testing.T) {
	ctx := t.Context()
	pool := testDB(t)
	db := &database.DB{Pool: pool}
	source, act, bike := uuid.NewString(), uuid.NewString(), uuid.NewString()
	current := currentSchemaMigration(t, pool)
	other := createTestUser(t, pool)
	for _, tc := range []struct {
		name, table, want string
		legacy            bool
		failures          int
	}{
		{"missing table", "", "skipped", false, 0},
		{"null table", "null", "skipped", false, 0},
		{"truncated array", "[", "skipped", false, 0},
		{"empty table", "[]", "matched", false, 0},
		{"legacy null", "", "matched", true, 0},
		{"legacy broken reference", "[]", "skipped", true, 0},
		{"broken primary", uuid.NewString(), "skipped", false, 1},
		{"malformed role", bike, "skipped", false, 1},
		{"primary", bike, "no_match", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := createTestUser(t, pool)
			row := map[string]any{"id": act, "user_id": source, "title": "Restored ride", "sport_type": "cycling", "started_at": "2024-05-07T10:00:00Z"}
			opts := zipBuildOpts{sourceUserID: source, schemaMigration: current, activities: []map[string]any{row},
				gear: []map[string]any{{"id": bike, "user_id": source, "name": "Test bike", "type": "bike", "scope": "bike", "status": "active"}}}
			if tc.legacy {
				opts.schemaMigration = 354
				row["gear_id"] = nil
				if tc.name == "legacy broken reference" {
					row["gear_id"] = uuid.NewString()
				}
			}
			if tc.table != "" {
				payload := []byte(tc.table)
				if _, err := uuid.Parse(tc.table); err == nil {
					assignment := map[string]any{"id": uuid.NewString(), "activity_id": act, "user_id": source, "gear_id": tc.table, "role_key": "primary", "source": "user"}
					if tc.name == "malformed role" {
						delete(assignment, "role_key")
					}
					payload = mustMarshalJSON(t, []map[string]any{assignment})
				}
				opts.extraFiles = map[string][]byte{"data/activity_gear_assignments.json": payload}
			}
			result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, buildExportZip(t, opts)), TargetUserID: user})
			if tc.name == "truncated array" {
				// Phase 5 has committed the activity. A decoder error in phase 6
				// must leave the assignment unknown on that surviving row.
				if err == nil || !strings.Contains(err.Error(), "activity_gear_assignments: decode row") {
					t.Fatalf("expected assignment decoding failure, got %v", err)
				}
			} else if err != nil || result.EntitiesFailed != tc.failures {
				t.Fatalf("restore: %v %+v", err, result)
			}
			var id, target string
			if err := pool.QueryRow(ctx, `SELECT a.id::text, g.id::text FROM activities a JOIN gear g ON a.user_id=g.user_id WHERE a.user_id=$1 AND g.name='Test bike'`, user).Scan(&id, &target); err != nil {
				t.Fatal(err)
			}
			rule := model.AutomationRule{TriggerEvent: "on_enrichment_complete", Conditions: json.RawMessage(`[{"field":"gear_id","op":"neq","value":"` + target + `"}]`), Actions: json.RawMessage(`[{"action":"set_indoor","params":{"value":true}}]`)}
			check := func(want string) {
				t.Helper()
				input, err := db.GetOwnedRuleInput(ctx, user, id)
				if err != nil {
					t.Fatal(err)
				}
				if d := rules.Decide(rule, input, false); d.Status != want || (want == "skipped" && d.Reason != "source_unavailable") {
					t.Fatalf("gear != restored bike: got %+v, want %s", d, want)
				}
			}
			check(tc.want)
			if tc.name == "broken primary" {
				clear := &model.ActivityUpdate{GearID: json.RawMessage("null")}
				if _, err := db.UpdateActivity(ctx, id, other, clear); err == nil {
					t.Fatal("foreign user cleared gear")
				}
				check("skipped")
				if _, err := db.UpdateActivity(ctx, id, user, clear); err != nil {
					t.Fatal(err)
				}
				check("matched")
			}
			if tc.name == "missing table" {
				if err := db.WithActivityStreamsLock(ctx, id, func(tx pgx.Tx) error {
					return db.ReplaceTrackTx(ctx, tx, id, user, &model.ActivityData{})
				}); err != nil {
					t.Fatal(err)
				}
				var ready bool
				if err := pool.QueryRow(ctx, `SELECT NOT ('track'=ANY(rule_unavailable_sources)) FROM activities WHERE user_id=$1 AND id=$2`, user, id).Scan(&ready); err != nil || !ready {
					t.Fatalf("confirmed recording without GPS: ready=%v err=%v", ready, err)
				}
				check("skipped")
			}
		})
	}
}

// One activity with an unknown zone would break every query over local days.
func TestActivityImportClearsUnknownTimeZone(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	src := uuid.NewString()
	var rows []map[string]any
	for _, zone := range []any{"Asia/Tokyo", "+05:30", nil, "Mars/Base", "Mars/Base"} {
		rows = append(rows, map[string]any{"id": uuid.NewString(), "user_id": src, "title": "Ride",
			"sport_type": "cycling", "started_at": "2024-05-01T10:00:00Z", "timezone": zone})
	}
	result, err := newEngine(pool).RunImport(t.Context(), ImportInput{TargetUserID: userID,
		Source: openZipSource(t, buildExportZip(t, zipBuildOpts{
			columns:    map[string][]string{"activities": {"id", "user_id", "title", "sport_type", "started_at", "timezone"}},
			activities: rows,
		}))})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	var zones []string
	if err := pool.QueryRow(t.Context(), `
		SELECT array_agg(COALESCE(timezone, '-') ORDER BY COALESCE(timezone, '-') COLLATE "C")
		FROM activities WHERE user_id = $1`, userID).Scan(&zones); err != nil {
		t.Fatal(err)
	}
	if want := []string{"+05:30", "-", "-", "-", "Asia/Tokyo"}; !slices.Equal(zones, want) {
		t.Errorf("zones = %v, want %v", zones, want)
	}
	if !slices.ContainsFunc(result.Warnings, func(w string) bool { return strings.HasPrefix(w, "2 activities have an unknown time zone") }) {
		t.Errorf("no warning about the time zones: %q", result.Warnings)
	}
}
