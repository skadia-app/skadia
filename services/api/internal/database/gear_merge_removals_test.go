package database

import (
	"errors"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestGearMergeSelectsSourceRemovalActivities(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	var gearIDs []string
	for _, name := range []string{"Target", "Source"} {
		item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatal(err)
		}
		gearIDs = append(gearIDs, item.ID)
	}
	assigned := insertGearAssignmentTestActivity(t, db, user, "Source assignment")
	removed := insertGearAssignmentTestActivity(t, db, user, "Source removal without assignment")
	targetOnly := insertGearAssignmentTestActivity(t, db, user, "Unrelated target assignment")
	for _, pair := range []struct{ activity, gear string }{{assigned, gearIDs[1]}, {removed, gearIDs[1]}, {targetOnly, gearIDs[0]}} {
		entry, err := db.AddActivityGearAssignment(ctx, user, pair.activity, pair.gear, "")
		if err != nil {
			t.Fatal(err)
		}
		if pair.activity == removed {
			if err := db.RemoveActivityGearAssignment(ctx, user, pair.activity, entry.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	want := []string{assigned, removed}
	slices.Sort(want)
	got, err := gearMergeActivityIDs(ctx, tx, user, gearIDs[1])
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("source activities=%v err=%v, want %v", got, err, want)
	}
	if err := validateGearMergeActivities(ctx, tx, user, gearIDs[1], []string{assigned}); !errors.Is(err, ErrGearMergeActivitiesChanged) {
		t.Fatalf("omitted removal activity: %v, want controlled changed-set error", err)
	}
	if err := validateGearMergeActivities(ctx, tx, user, gearIDs[1], want); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.MergeGear(ctx, user, gearIDs[0], gearIDs[1]); err != nil {
		t.Fatal(err)
	}
	var kept bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM activity_gear_removals WHERE activity_id=$1 AND gear_id=$2)`, removed, gearIDs[0]).Scan(&kept); err != nil || !kept {
		t.Fatalf("source removal transferred=%v err=%v", kept, err)
	}
}

func TestGearMergeLeavesUnrelatedTargetRemovalUntouched(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	var gearIDs []string
	for _, name := range []string{"Target", "Source"} {
		item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatal(err)
		}
		gearIDs = append(gearIDs, item.ID)
	}
	targetOnly := insertGearAssignmentTestActivity(t, db, user, "Target-only prior import")
	// The same normal stored combination used by the scoped cleanup tests.
	if _, err := db.Pool.Exec(ctx, `WITH assigned AS (
		INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source)
		VALUES ($1,$2,$3,'primary','import'))
		INSERT INTO activity_gear_removals(activity_id,gear_id) VALUES ($2,$3)`, user, targetOnly, gearIDs[0]); err != nil {
		t.Fatal(err)
	}
	if err := db.MergeGear(ctx, user, gearIDs[0], gearIDs[1]); err != nil {
		t.Fatal(err)
	}
	var kept bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM activity_gear_removals WHERE activity_id=$1 AND gear_id=$2)`, targetOnly, gearIDs[0]).Scan(&kept); err != nil || !kept {
		t.Fatalf("unrelated target-only removal kept=%v err=%v", kept, err)
	}
}
