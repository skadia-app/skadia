package database

import (
	"context"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestSetUserPrimaryGearTxCountsTargetOnce(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	bikeA, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Alfa Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear bike A: %v", err)
	}
	bikeB, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Bravo Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear bike B: %v", err)
	}
	first := insertGearAssignmentTestActivity(t, db, userID, "user-primary-first")
	second := insertGearAssignmentTestActivity(t, db, userID, "user-primary-second")
	for _, activityID := range []string{first, second} {
		// A becomes primary, B is added next to it as additional gear.
		for _, g := range []*model.Gear{bikeA, bikeB} {
			if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, g.ID, ""); err != nil {
				t.Fatalf("add %s: %v", g.Name, err)
			}
		}
	}
	assertGearActivities(t, db, map[string]int{bikeA.ID: 2, bikeB.ID: 2})

	impacted, err := SetUserPrimaryGearTx(ctx, db.Pool, userID, bikeB.ID, []string{first, second})
	if err != nil {
		t.Fatalf("SetUserPrimaryGearTx: %v", err)
	}
	if !slices.Contains(impacted, bikeA.ID) || !slices.Contains(impacted, bikeB.ID) {
		t.Fatalf("impacted = %v, want both bikes", impacted)
	}
	if err := db.RefreshDirectGearUsage(ctx, userID, impacted); err != nil {
		t.Fatalf("RefreshDirectGearUsage: %v", err)
	}
	// The correction replaces A; B keeps one row per activity.
	for _, activityID := range []string{first, second} {
		assertGearRoles(t, db, userID, activityID, map[string]string{bikeB.ID: "primary"})
	}
	assertGearActivities(t, db, map[string]int{bikeA.ID: 0, bikeB.ID: 2})
}

func TestSetUserPrimaryGearTxMergesRowsOfCurrentPrimary(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	bike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Charlie Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear: %v", err)
	}
	activityID := insertGearAssignmentTestActivity(t, db, userID, "user-primary-same")
	if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, bike.ID, ""); err != nil {
		t.Fatalf("add bike: %v", err)
	}
	if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, bike.ID, "carried"); err != nil {
		t.Fatalf("add bike as carried: %v", err)
	}
	// Two roles on one activity are still one use.
	assertGearActivities(t, db, map[string]int{bike.ID: 1})

	impacted, err := SetUserPrimaryGearTx(ctx, db.Pool, userID, bike.ID, []string{activityID})
	if err != nil {
		t.Fatalf("SetUserPrimaryGearTx: %v", err)
	}
	if !slices.Equal(impacted, []string{bike.ID}) {
		t.Fatalf("impacted = %v, want the bike whose duplicate row was dropped", impacted)
	}
	if err := db.RefreshDirectGearUsage(ctx, userID, impacted); err != nil {
		t.Fatalf("RefreshDirectGearUsage: %v", err)
	}
	assertGearRoles(t, db, userID, activityID, map[string]string{bike.ID: "primary"})
	assertGearActivities(t, db, map[string]int{bike.ID: 1})

	// Nothing left to change: no refresh needed.
	impacted, err = SetUserPrimaryGearTx(ctx, db.Pool, userID, bike.ID, []string{activityID})
	if err != nil {
		t.Fatalf("SetUserPrimaryGearTx again: %v", err)
	}
	if impacted != nil {
		t.Fatalf("impacted = %v, want none", impacted)
	}
}
