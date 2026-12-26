package database

import (
	"context"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestResolveSportConflictAppliesModifierOnlyResolution(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := context.Background()

	act, err := db.InsertActivity(ctx, userID, &model.ActivityData{
		SportType:            "cycling",
		StartedAt:            time.Now().UTC(),
		SportConflictPending: true,
		IsElectric:           false,
		IsIndoor:             false,
		IsVirtual:            true,
	})
	if err != nil {
		t.Fatalf("InsertActivity: %v", err)
	}

	isElectric := true
	isVirtual := false
	affected, err := db.ResolveSportConflict(ctx, act.ID, userID, &SportConflictResolution{
		IsElectric: &isElectric,
		IsVirtual:  &isVirtual,
	})
	if err != nil {
		t.Fatalf("ResolveSportConflict: %v", err)
	}
	if !affected {
		t.Fatal("ResolveSportConflict affected no rows")
	}

	reloaded, err := db.GetActivity(ctx, act.ID)
	if err != nil {
		t.Fatalf("GetActivity: %v", err)
	}
	if reloaded.SportConflictPending {
		t.Fatal("sport conflict still pending")
	}
	if !reloaded.SportTypeIsManual || !reloaded.IsElectric || reloaded.IsVirtual || reloaded.Counting.Excluded("heatmap") {
		t.Fatalf("manual/electric/virtual/heatmap = %v/%v/%v/%v, want true/true/false/false",
			reloaded.SportTypeIsManual, reloaded.IsElectric, reloaded.IsVirtual, reloaded.Counting.Excluded("heatmap"))
	}
}

func TestResolveSportConflictAppliesCompleteSourceTuple(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := context.Background()

	act, err := db.InsertActivity(ctx, userID, &model.ActivityData{
		SportType:            "cycling",
		SubType:              "mountain",
		StartedAt:            time.Now().UTC(),
		SportConflictPending: true,
		IsElectric:           true,
		IsIndoor:             true,
	})
	if err != nil {
		t.Fatalf("InsertActivity: %v", err)
	}

	// Choosing the source without e-assist: subtype changes, the disputed
	// modifier is cleared explicitly, the undisputed one is left untouched.
	isElectric := false
	affected, err := db.ResolveSportConflict(ctx, act.ID, userID, &SportConflictResolution{
		SportType:  "cycling",
		SubType:    "road",
		IsElectric: &isElectric,
	})
	if err != nil {
		t.Fatalf("ResolveSportConflict: %v", err)
	}
	if !affected {
		t.Fatal("ResolveSportConflict affected no rows")
	}

	reloaded, err := db.GetActivity(ctx, act.ID)
	if err != nil {
		t.Fatalf("GetActivity: %v", err)
	}
	if reloaded.SportConflictPending {
		t.Fatal("sport conflict still pending")
	}
	if reloaded.SportType != "cycling" || reloaded.SubType == nil || *reloaded.SubType != "road" {
		t.Fatalf("sport tuple = %q/%v, want cycling/road", reloaded.SportType, reloaded.SubType)
	}
	if reloaded.IsElectric || !reloaded.IsIndoor {
		t.Fatalf("electric/indoor = %v/%v, want false/true", reloaded.IsElectric, reloaded.IsIndoor)
	}
}

func TestResolveSportConflictKeepsManualHeatmapExclusion(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := context.Background()

	insert := func(isVirtual bool) string {
		t.Helper()
		act, err := db.InsertActivity(ctx, userID, &model.ActivityData{
			SportType:            "cycling",
			StartedAt:            time.Now().UTC(),
			SportConflictPending: true,
			IsVirtual:            isVirtual,
		})
		if err != nil {
			t.Fatalf("InsertActivity: %v", err)
		}
		if _, err := db.Pool.Exec(ctx, `UPDATE activities SET exclude_from_heatmap = true WHERE id = $1`, act.ID); err != nil {
			t.Fatalf("set exclude_from_heatmap: %v", err)
		}
		return act.ID
	}
	resolveNonVirtual := func(id string) *model.Activity {
		t.Helper()
		isVirtual := false
		affected, err := db.ResolveSportConflict(ctx, id, userID, &SportConflictResolution{
			SportType: "cycling",
			IsVirtual: &isVirtual,
		})
		if err != nil || !affected {
			t.Fatalf("ResolveSportConflict: affected=%v err=%v", affected, err)
		}
		reloaded, err := db.GetActivity(ctx, id)
		if err != nil {
			t.Fatalf("GetActivity: %v", err)
		}
		return reloaded
	}

	// Manually excluded, non-virtual activity: the exclusion survives.
	if got := resolveNonVirtual(insert(false)); got.IsVirtual || !got.Counting.Excluded("heatmap") {
		t.Fatalf("non-virtual: virtual/excluded = %v/%v, want false/true", got.IsVirtual, got.Counting.Excluded("heatmap"))
	}
	// Virtual activity resolved as non-virtual: the virtual exclusion is lifted.
	if got := resolveNonVirtual(insert(true)); got.IsVirtual || got.Counting.Excluded("heatmap") {
		t.Fatalf("virtual: virtual/excluded = %v/%v, want false/false", got.IsVirtual, got.Counting.Excluded("heatmap"))
	}
}
