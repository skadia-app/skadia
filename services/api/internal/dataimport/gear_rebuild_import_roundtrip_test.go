package dataimport

// TestGearRebuildTablesImportRoundtrip verifies that the three tables added in
// migration 000355 (activity_gear_assignments, gear_schema_definitions,
// gear_component_swap_events) are registered in allTables() and survive a
// full export->wipe->import cycle with correct user_id isolation.
//
// Phase ordering: gear_schema_definitions = Phase 3 (user FK only);
// activity_gear_assignments + gear_component_swap_events = Phase 4 (FK to gear
// and activities, which are imported in earlier phases).

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

// TestGearRebuildTablesRegisteredInAllTables verifies that all three new gear
// tables are present in allTables() with the expected phase numbers.
func TestGearRebuildTablesRegisteredInAllTables(t *testing.T) {
	want := map[string]int{
		"gear_schema_definitions":    3,
		"activity_gear_assignments":  6,
		"gear_component_swap_events": 4,
	}

	found := make(map[string]int)
	for _, spec := range allTables() {
		if _, ok := want[spec.Name]; ok {
			found[spec.Name] = spec.Phase
		}
	}

	for name, wantPhase := range want {
		if gotPhase, ok := found[name]; !ok {
			t.Errorf("allTables(): missing spec for %q", name)
		} else if gotPhase != wantPhase {
			t.Errorf("allTables(): %q phase = %d, want %d", name, gotPhase, wantPhase)
		}
	}
}

// TestGearRebuildTablesImportRoundtrip seeds three rows (one per new table),
// runs the import engine, and asserts they appear under the target user_id.
func TestGearRebuildTablesImportRoundtrip(t *testing.T) {
	pool := testDB(t)
	targetUserID := createTestUser(t, pool)
	srcUser := uuid.New().String()
	ctx := context.Background()

	gearOldID := uuid.New().String()
	actOldID := uuid.New().String()
	schemaDefOldID := uuid.New().String()
	assignmentOldID := uuid.New().String()
	swapEventOldID := uuid.New().String()
	now := time.Now().UTC()

	// Wire columns.json so the engine knows which columns to expect.
	// activities.gear_id is included so the activities-INSERT fires the
	// fn_mirror_activity_gear_to_aga trigger; this is the realistic shape
	// of a GDPR export and the original failure surface of Critic-4 #1.
	cols := map[string][]string{
		"gear": {
			"id", "user_id", "name", "type", "status", "scope",
			"created_at", "updated_at",
		},
		"activities": {
			"id", "user_id", "title", "sport_type", "started_at", "ended_at",
			"visibility", "is_manual_entry", "gear_id", "created_at", "updated_at",
		},
		"gear_schema_definitions": {
			"id", "user_id", "type_key", "definition", "created_at", "updated_at",
		},
		"activity_gear_assignments": {
			"id", "user_id", "activity_id", "gear_id", "role_key", "source",
			"created_at", "updated_at",
		},
		"gear_component_swap_events": {
			"id", "user_id", "gear_id", "slot_key", "swap_date", "created_at",
		},
	}

	colsBytes, _ := json.Marshal(cols)
	gearRows, _ := json.Marshal([]map[string]any{{
		"id": gearOldID, "user_id": srcUser, "name": "Roundtrip Bike",
		"type": "bike", "status": "active", "scope": "bike",
		"created_at": now.Format(time.RFC3339), "updated_at": now.Format(time.RFC3339),
	}})
	actRows, _ := json.Marshal([]map[string]any{{
		"id": actOldID, "user_id": srcUser, "title": "Roundtrip Ride",
		"sport_type": "cycling", "started_at": now.Format(time.RFC3339),
		"ended_at":   now.Add(time.Hour).Format(time.RFC3339),
		"visibility": "private", "is_manual_entry": false,
		"gear_id":    gearOldID,
		"created_at": now.Format(time.RFC3339), "updated_at": now.Format(time.RFC3339),
	}})
	schemaDefRows, _ := json.Marshal([]map[string]any{{
		"id": schemaDefOldID, "user_id": srcUser, "type_key": "custom_roundtrip_bike",
		"definition": `{"label":"Custom Bike"}`,
		"created_at": now.Format(time.RFC3339), "updated_at": now.Format(time.RFC3339),
	}})
	assignmentRows, _ := json.Marshal([]map[string]any{{
		"id": assignmentOldID, "user_id": srcUser,
		"activity_id": actOldID, "gear_id": gearOldID,
		"role_key": "primary", "source": "test",
		"created_at": now.Format(time.RFC3339), "updated_at": now.Format(time.RFC3339),
	}})
	swapEventRows, _ := json.Marshal([]map[string]any{{
		"id": swapEventOldID, "user_id": srcUser, "gear_id": gearOldID,
		"slot_key": "chain", "swap_date": now.Format(time.RFC3339),
		"created_at": now.Format(time.RFC3339),
	}})

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: 354,
		extraFiles: map[string][]byte{
			"columns.json":                         colsBytes,
			"data/gear.json":                       gearRows,
			"data/activities.json":                 actRows,
			"data/gear_schema_definitions.json":    schemaDefRows,
			"data/activity_gear_assignments.json":  assignmentRows,
			"data/gear_component_swap_events.json": swapEventRows,
		},
	})

	src := openZipSource(t, zipPath)
	eng := newEngine(pool)
	_, err := eng.RunImport(ctx, ImportInput{
		Source:       src,
		TargetUserID: targetUserID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// Assert all three tables have exactly one row for the target user.
	// activity_gear_assignments: exactly one row, and it must be the
	// user-authoritative one (source='test'), not a mirror row produced
	// by the activities-INSERT trigger. Critic-4 #1: without the
	// importer-side skip flag the trigger creates a source='mirror'
	// row first; the user-source INSERT then collides with the partial
	// unique index on (activity_id) WHERE role_key='primary' and the
	// authoritative row is silently lost.
	assertRowCount(t, pool, "gear_schema_definitions", targetUserID, 1)
	assertRowCount(t, pool, "activity_gear_assignments", targetUserID, 1)
	assertRowCount(t, pool, "gear_component_swap_events", targetUserID, 1)

	var agaSource string
	if err := pool.QueryRow(ctx, `
		SELECT source FROM activity_gear_assignments
		 WHERE user_id = $1 AND role_key = 'primary'
	`, targetUserID).Scan(&agaSource); err != nil {
		t.Fatalf("query aga source: %v", err)
	}
	if agaSource != "test" {
		t.Errorf("aga.source = %q, want %q (user-authoritative export row should not be replaced by mirror row)", agaSource, "test")
	}

	// Assert per-user isolation: source user_id never leaks into the target user's data.
	var count int
	for _, table := range []string{
		"gear_schema_definitions", "activity_gear_assignments", "gear_component_swap_events",
	} {
		if err := pool.QueryRow(ctx,
			"SELECT COUNT(*) FROM "+table+" WHERE user_id = $1", srcUser,
		).Scan(&count); err != nil {
			t.Fatalf("isolation check %s: %v", table, err)
		}
		if count > 0 {
			t.Errorf("user isolation breach: %s has %d rows for srcUser", table, count)
		}
	}

	// Assert activity_gear_assignments FKs were remapped to the target user's rows.
	var assignedGearUserID, assignedActUserID string
	if err := pool.QueryRow(ctx, `
		SELECT g.user_id, a.user_id
		FROM activity_gear_assignments aga
		JOIN gear g ON g.id = aga.gear_id
		JOIN activities a ON a.id = aga.activity_id
		WHERE aga.user_id = $1
	`, targetUserID).Scan(&assignedGearUserID, &assignedActUserID); err != nil {
		t.Fatalf("query assignment join: %v", err)
	}
	if assignedGearUserID != targetUserID {
		t.Errorf("assignment gear_id points to wrong user: want %q, got %q", targetUserID, assignedGearUserID)
	}
	if assignedActUserID != targetUserID {
		t.Errorf("assignment activity_id points to wrong user: want %q, got %q", targetUserID, assignedActUserID)
	}
}

// TestGearRebuildImportBackfillsLegacyAGAForLegacyGearID covers the orphan
// case (Critic-4 #1, second branch): the export has activities.gear_id set but
// no corresponding aga export row. After Wave-5/Cluster I drops the
// activities.gear_id column, the legacy field is captured during Phase 5
// (in-memory map[newActID]newGearID) and replayed by Phase 6c
// (backfillLegacyGearAssignments). The synthesized aga row carries
// source='legacy' to mark its origin; ON CONFLICT DO NOTHING preserves
// any user-authoritative aga from the export.
func TestGearRebuildImportBackfillsLegacyAGAForLegacyGearID(t *testing.T) {
	pool := testDB(t)
	targetUserID := createTestUser(t, pool)
	srcUser := uuid.New().String()
	ctx := context.Background()

	gearOldID := uuid.New().String()
	actOldID := uuid.New().String()
	now := time.Now().UTC()

	cols := map[string][]string{
		"gear": {
			"id", "user_id", "name", "type", "status", "scope",
			"created_at", "updated_at",
		},
		"activities": {
			"id", "user_id", "title", "sport_type", "started_at", "ended_at",
			"visibility", "is_manual_entry", "gear_id", "created_at", "updated_at",
		},
	}

	colsBytes, _ := json.Marshal(cols)
	gearRows, _ := json.Marshal([]map[string]any{{
		"id": gearOldID, "user_id": srcUser, "name": "Legacy Bike",
		"type": "bike", "status": "active", "scope": "bike",
		"created_at": now.Format(time.RFC3339), "updated_at": now.Format(time.RFC3339),
	}})
	actRows, _ := json.Marshal([]map[string]any{{
		"id": actOldID, "user_id": srcUser, "title": "Legacy Ride",
		"sport_type": "cycling", "started_at": now.Format(time.RFC3339),
		"ended_at":   now.Add(time.Hour).Format(time.RFC3339),
		"visibility": "private", "is_manual_entry": false,
		"gear_id":    gearOldID,
		"created_at": now.Format(time.RFC3339), "updated_at": now.Format(time.RFC3339),
	}})
	// Note: NO data/activity_gear_assignments.json — simulates legacy export.

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: 354,
		extraFiles: map[string][]byte{
			"columns.json":         colsBytes,
			"data/gear.json":       gearRows,
			"data/activities.json": actRows,
		},
	})

	src := openZipSource(t, zipPath)
	eng := newEngine(pool)
	if _, err := eng.RunImport(ctx, ImportInput{
		Source:       src,
		TargetUserID: targetUserID,
	}); err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// Exactly one aga row, source='legacy' (synthesized by Phase 6c backfill
	// from the captured rawRow["gear_id"] map; the column itself was dropped).
	var count int
	var source string
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*), MAX(source) FROM activity_gear_assignments
		 WHERE user_id = $1 AND role_key = 'primary'
	`, targetUserID).Scan(&count, &source); err != nil {
		t.Fatalf("count aga: %v", err)
	}
	if count != 1 {
		t.Errorf("expected 1 backfilled aga row, got %d", count)
	}
	if source != "legacy" {
		t.Errorf("expected source='legacy' from Phase 6c backfill, got %q", source)
	}
}

func TestImportChainRotationWithChildFirstComponents(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	target := createTestUser(t, pool)
	source, gear, group := uuid.NewString(), uuid.NewString(), uuid.NewString()
	root, drive := uuid.NewString(), uuid.NewString()
	active, spare := uuid.NewString(), uuid.NewString()

	// The export does not guarantee a parent-first order for components.
	archive := buildExportZip(t, zipBuildOpts{
		sourceUserID:    source,
		schemaMigration: currentSchemaMigration(t, pool),
		gear: []map[string]any{{
			"id": gear, "user_id": source, "name": "Rotation Bike", "type": "bike",
		}},
		extraFiles: map[string][]byte{
			"data/gear_components.json": mustMarshalJSON(t, []map[string]any{
				{"id": active, "gear_id": gear, "name": "A", "type": "chain", "parent_component_id": drive},
				{"id": drive, "gear_id": gear, "name": "Drive", "type": "assembly", "parent_component_id": root},
				{"id": root, "gear_id": gear, "name": "Frame", "type": "frame", "parent_component_id": nil},
				{"id": spare, "gear_id": gear, "name": "B", "type": "chain", "parent_component_id": nil},
			}),
			"data/chain_rotation_groups.json": mustMarshalJSON(t, []map[string]any{{
				"id": group, "user_id": source, "gear_id": gear, "name": "Rotation",
				"swap_interval_metric_key": "distance_m", "swap_interval_value": 500000,
			}}),
			"data/chain_rotation_members.json": mustMarshalJSON(t, []map[string]any{
				{"id": uuid.NewString(), "group_id": group, "component_id": spare, "position": 2, "is_active": false},
				{"id": uuid.NewString(), "group_id": group, "component_id": active, "position": 1, "is_active": true},
			}),
		},
	})
	result, err := newEngine(pool).RunImport(ctx, ImportInput{
		Source: openZipSource(t, archive), TargetUserID: target,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.EntitiesFailed != 0 || result.EntitiesSkipped != 0 {
		t.Fatalf("failed %d, skipped %d, errors %v, warnings %v", result.EntitiesFailed, result.EntitiesSkipped, result.Errors, result.Warnings)
	}

	var members, mounted, stored int
	err = pool.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE m.position = 1 AND m.is_active AND c.name = 'A'
		                        AND p.name = 'Drive' AND r.name = 'Frame' AND r.parent_component_id IS NULL),
		       count(*) FILTER (WHERE m.position = 2 AND NOT m.is_active AND c.name = 'B'
		                        AND c.parent_component_id IS NULL)
		  FROM gear g
		  JOIN chain_rotation_groups gr ON gr.gear_id = g.id AND gr.user_id = g.user_id
		  JOIN chain_rotation_members m ON m.group_id = gr.id
		  JOIN gear_components c ON c.id = m.component_id AND c.gear_id = g.id
		  LEFT JOIN gear_components p ON p.id = c.parent_component_id AND p.gear_id = g.id
		  LEFT JOIN gear_components r ON r.id = p.parent_component_id AND r.gear_id = g.id
		 WHERE g.user_id = $1 AND g.id <> $2 AND gr.id <> $3
		   AND gr.swap_interval_metric_key = 'distance_m' AND gr.swap_interval_value = 500000
	`, target, gear, group).Scan(&members, &mounted, &stored)
	if err != nil {
		t.Fatal(err)
	}
	if members != 2 || mounted != 1 || stored != 1 {
		t.Errorf("restored members=%d, nested active=%d, spare=%d, want 2/1/1", members, mounted, stored)
	}
}

func TestImportRejectsComponentParentCycle(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	target := createTestUser(t, pool)
	source, gear := uuid.NewString(), uuid.NewString()
	a, b := uuid.NewString(), uuid.NewString()
	archive := buildExportZip(t, zipBuildOpts{
		sourceUserID:    source,
		schemaMigration: currentSchemaMigration(t, pool),
		gear: []map[string]any{{
			"id": gear, "user_id": source, "name": "Cycle Bike", "type": "bike",
		}},
		extraFiles: map[string][]byte{
			"data/chain_rotation_groups.json": mustMarshalJSON(t, []map[string]any{{
				"id": uuid.NewString(), "user_id": source, "gear_id": gear, "name": "Rotation",
			}}),
			"data/gear_components.json": mustMarshalJSON(t, []map[string]any{
				{"id": a, "gear_id": gear, "name": "A", "type": "assembly", "parent_component_id": b},
				{"id": b, "gear_id": gear, "name": "B", "type": "assembly", "parent_component_id": a},
			}),
		},
	})
	_, err := newEngine(pool).RunImport(ctx, ImportInput{
		Source: openZipSource(t, archive), TargetUserID: target,
	})
	if err == nil || !strings.Contains(err.Error(), "component parent cycle") {
		t.Fatalf("expected a component parent cycle error, got %v", err)
	}
	assertRowCount(t, pool, "chain_rotation_groups", target, 0)
	var count int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM gear_components c JOIN gear g ON c.gear_id = g.id WHERE g.user_id = $1
	`, target).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expected component rollback, got %d rows, err %v", count, err)
	}
}

func TestWorkshopRestoreStoredAssembly(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	userID := createTestUser(t, pool)
	source, root := uuid.NewString(), uuid.NewString()
	archive := buildExportZip(t, zipBuildOpts{
		sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool),
		extraFiles: map[string][]byte{
			"data/workshop_accounts.json": mustMarshalJSON(t, []map[string]any{
				{"user_id": source, "last_part_number": 98, "zone": "Europe/Berlin", "taken_over_at": "2026-01-02T00:00:00Z", "revision": 4},
			}),
			"data/gear_components.json": mustMarshalJSON(t, []map[string]any{
				{"id": uuid.NewString(), "user_id": source, "gear_id": nil, "name": "Tyre", "type": "tyre", "part_number": 72, "status": "stored", "parent_component_id": root},
				{"id": root, "user_id": source, "gear_id": nil, "name": "Wheel", "type": "wheel", "part_number": 17, "status": "stored", "parent_component_id": nil},
			}),
		},
	})
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, archive), TargetUserID: userID})
	if err != nil {
		t.Fatal(err)
	}
	if result.EntitiesFailed != 0 {
		t.Fatal(result.Errors)
	}
	var count int
	err = pool.QueryRow(ctx, `SELECT count(*) FROM gear_components c JOIN gear_components p ON p.id=c.parent_component_id
 JOIN workshop_accounts a ON a.user_id=c.user_id
 WHERE c.user_id=$1 AND c.gear_id IS NULL AND p.gear_id IS NULL AND c.part_number=72 AND p.part_number=17
 AND a.zone='Europe/Berlin' AND a.last_part_number=98 AND a.revision=1 AND a.taken_over_at IS NULL`, userID).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("stored assembly count %d: %v", count, err)
	}
}

func TestWorkshopRestoreAssignmentReview(t *testing.T) {
	pool := testDB(t)
	owner, source, gear, activity := createTestUser(t, pool), uuid.NewString(), uuid.NewString(), uuid.NewString()
	started := time.Now().UTC().Truncate(time.Microsecond)
	archive := buildExportZip(t, zipBuildOpts{
		sourceUserID: source,
		gear:         []map[string]any{{"id": gear, "user_id": source, "name": "Tour", "type": "bike", "scope": "bike"}},
		activities:   []map[string]any{{"id": activity, "user_id": source, "sport_type": "cycling", "started_at": started}},
		extraFiles: map[string][]byte{"data/workshop_assignment_reviews.json": mustMarshalJSON(t, []map[string]any{
			{"user_id": source, "activity_id": activity, "gear_id": gear, "started_at": started, "source": "rule"},
		})},
	})
	if _, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: openZipSource(t, archive), TargetUserID: owner}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM workshop_assignment_reviews r
 JOIN activities a ON a.id=r.activity_id AND a.user_id=r.user_id
 JOIN gear g ON g.id=r.gear_id AND g.user_id=r.user_id
 WHERE r.user_id=$1 AND r.started_at=$2 AND r.source='rule'`, owner, started).Scan(&count); err != nil || count != 1 {
		t.Fatalf("restored proposals %d: %v", count, err)
	}
	assertRowCount(t, pool, "activity_gear_assignments", owner, 0)
}

func TestWorkshopRestoreRespectsExistingHistory(t *testing.T) {
	pool := testDB(t)
	owner, source, gear, activity := createTestUser(t, pool), uuid.NewString(), uuid.NewString(), uuid.NewString()
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	restore := func(withAssignment bool) error {
		opts := zipBuildOpts{sourceUserID: source, schemaMigration: currentSchemaMigration(t, pool), gear: []map[string]any{{"id": gear, "user_id": source, "name": "Tour", "type": "bike", "scope": "bike"}}}
		if withAssignment {
			opts.activities = []map[string]any{{"id": activity, "user_id": source, "sport_type": "cycling", "started_at": at.Add(-time.Hour)}}
			opts.extraFiles = map[string][]byte{"data/activity_gear_assignments.json": mustMarshalJSON(t, []map[string]any{{"id": uuid.NewString(), "user_id": source, "activity_id": activity, "gear_id": gear, "source": "user", "role_key": "primary"}})}
		}
		_, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, buildExportZip(t, opts)), TargetUserID: owner})
		return err
	}
	if err := restore(false); err != nil {
		t.Fatal(err)
	}
	db := database.DB{Pool: pool}
	view, err := db.WorkshopView(ctx, owner, database.WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	r := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []database.WorkshopChange{{Kind: "takeover", At: at, Target: database.WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)}}}
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	result, err := db.CommitWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	// Record the gear as stored before the takeover. An unknown state alone
	// would not contradict the restored assignment.
	var restored string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM gear WHERE user_id=$1`, owner).Scan(&restored); err != nil {
		t.Fatal(err)
	}
	r = database.WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision, Changes: []database.WorkshopChange{{Kind: "status", At: at.Add(-2 * time.Hour), Target: database.WorkshopRef{Kind: "gear", ID: restored}, Data: json.RawMessage(`{"state":"stored"}`)}}}
	if preview, err = db.PreviewWorkshop(ctx, owner, r); err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	if _, err = db.CommitWorkshop(ctx, owner, r); err != nil {
		t.Fatal(err)
	}
	// The archived use stays and shows up as a contradiction to review.
	if err = restore(true); err != nil {
		t.Fatal(err)
	}
	assertRowCount(t, pool, "activity_gear_assignments", owner, 1)
	if view, err = db.WorkshopView(ctx, owner, database.WorkshopQuery{Section: "conflicts"}); err != nil || len(view.Conflicts) != 1 {
		t.Fatalf("contradictions %d: %v", len(view.Conflicts), err)
	}
}
