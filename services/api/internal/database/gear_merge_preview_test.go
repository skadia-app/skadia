package database

import (
	"errors"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// TestGearMergePreview checks that the preview states the outcome, changes
// nothing, and that only this outcome can be confirmed.
func TestGearMergePreview(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := t.Context()
	run := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	primary := gearMergeCreateGear(t, db, userID, "Tour bike")
	source := gearMergeCreateGear(t, db, userID, "Tour bike copy")
	third := gearMergeCreateGear(t, db, userID, "Tour bike 3")
	shared, own := gearMergeActivity(t, db, userID), gearMergeActivity(t, db, userID)
	run(`UPDATE activities SET distance_m = CASE id WHEN $1 THEN 10000 ELSE 5000 END WHERE id IN ($1, $2)`, shared, own)
	gearMergeAssign(t, db, userID, shared, primary, "accessory", 0)
	gearMergeAssign(t, db, userID, shared, source, "primary", 0)
	gearMergeAssign(t, db, userID, own, source, "primary", 0)
	for _, id := range []string{primary, source} {
		if err := db.UpdateGearStatsOwnerVerified(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	gearMergeComponent(t, db, source, "Chain")
	gearMergeDocument(t, db, userID, source)
	run(`UPDATE gear SET purchase_price = 1200, currency = 'EUR' WHERE id = $1`, source)
	run(`INSERT INTO bike_setups (gear_id, name) VALUES ($1, 'Travel')`, source)
	run(`INSERT INTO chain_rotation_groups (user_id, gear_id, name) VALUES ($1, $2, 'Chains')`, userID, source)
	for _, kept := range []string{primary, third} {
		if err := db.SetGearDistinct(ctx, userID, source, kept, true); err != nil {
			t.Fatal(err)
		}
	}

	preview, err := db.PreviewGearMerge(ctx, userID, primary, source)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Digest == "" || len(preview.Conflicts) != 0 || preview.Result == nil || preview.KeepsAlias || preview.SharedActivities != 1 {
		t.Fatalf("preview %+v", preview)
	}
	distance := func(u MergeUsage) [2]float64 {
		return [2]float64{u.Totals[workshop.DistanceM].Value, u.Totals[workshop.Uses].Value}
	}
	if a, b, c := distance(preview.Source.MergeUsage), distance(preview.Primary.MergeUsage), distance(*preview.Result); a != [2]float64{15000, 2} || b != [2]float64{10000, 1} || c != [2]float64{15000, 2} {
		t.Errorf("distance and uses: source %v, primary %v, result %v", a, b, c)
	}
	if preview.Source.LastUsedAt == nil || preview.Result.LastUsedAt == nil {
		t.Error("last use is missing")
	}
	for kind, want := range map[string]int{"activities": 2, "documents": 1, "parts": 1, "costs": 1, "setups": 1, "rotations": 1, "rules": 0, "tasks": 0} {
		if got, ok := preview.Moved[kind]; !ok || got != want {
			t.Errorf("moved %s = %d, want %d", kind, got, want)
		}
	}
	if !gearMergeRowExists(t, db, `SELECT FROM gear g JOIN bike_setups s ON s.gear_id = g.id WHERE g.id = $1`, source) {
		t.Fatal("the preview changed the account")
	}

	run(`UPDATE gear SET notes = 'changed meanwhile' WHERE id = $1`, source)
	_, err = db.MergeGear(ctx, userID, primary, source, preview.Digest)
	if conflict, ok := errors.AsType[*GearMergeConflict](err); !ok || conflict.Reason != GearMergeConflictChanged {
		t.Fatalf("stale confirmation: %v", err)
	}
	if !gearMergeRowExists(t, db, `SELECT FROM gear WHERE id = $1`, source) {
		t.Fatal("a stale confirmation merged the items")
	}
	if preview, err = db.PreviewGearMerge(ctx, userID, primary, source); err != nil {
		t.Fatal(err)
	}
	if _, err = db.MergeGear(ctx, userID, primary, source, preview.Digest); err != nil {
		t.Fatal(err)
	}
	if !gearMergeRowExists(t, db, `SELECT FROM gear WHERE id = $1 AND total_distance_m = 15000 AND total_activities = 2`, primary) {
		t.Error("totals differ from the preview")
	}
	if !gearMergeRowExists(t, db, `SELECT FROM activity_gear_assignments WHERE activity_id = $1
	 HAVING count(*) = 1 AND bool_and(gear_id = $2 AND role_key = 'primary')`, shared, primary) {
		t.Error("the shared activity has to keep one main assignment")
	}
	pairs, err := db.ListDistinctGear(ctx, userID)
	if err != nil || len(pairs) != 1 || pairs[0].GearIDs != gearPair(primary, third) {
		t.Errorf("kept pairs after the merge = %+v, %v", pairs, err)
	}
}

func TestGearMergePreviewListsEveryConflict(t *testing.T) {
	db, userID := gearTestDB(t)
	primary := gearMergeCreateGear(t, db, userID, "Gravel bike")
	source := gearMergeCreateGear(t, db, userID, "Gravel bike copy")
	if _, err := db.Pool.Exec(t.Context(), `UPDATE gear SET purchase_price = CASE id WHEN $1 THEN 900 ELSE 950 END,
	 garmin_gear_id = 'provider-' || id::text WHERE id IN ($1, $2)`, primary, source); err != nil {
		t.Fatal(err)
	}
	preview, err := db.PreviewGearMerge(t.Context(), userID, primary, source)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(preview.Conflicts, []string{GearMergeConflictPurchase, GearMergeConflictExternalID}) ||
		preview.Digest != "" || preview.Result != nil || preview.Source.Name != "Gravel bike copy" {
		t.Errorf("blocked preview %+v", preview)
	}
}
