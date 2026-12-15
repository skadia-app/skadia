package database

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func activityEditTestDB(t *testing.T) (*DB, string, string) {
	t.Helper()
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}
	userID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO users (id, username, email, registration_source)
		VALUES ($1, $2, $3, 'test')`, userID, "edit-"+userID[:8], userID+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(ctx, "DELETE FROM users WHERE id = $1", userID) })
	a, err := db.InsertActivity(ctx, userID, &model.ActivityData{
		StartedAt: time.Date(2032, 3, 4, 5, 6, 7, 0, time.UTC), SportType: "running",
	})
	if err != nil {
		t.Fatal(err)
	}
	return db, userID, a.ID
}

func TestActivityEditPartialSportAndMetadata(t *testing.T) {
	db, user, id := activityEditTestDB(t)
	ctx := context.Background()
	before, after, err := db.UpdateActivityWithSnapshot(ctx, id, user, &model.ActivityUpdate{
		SubType: new("treadmill"), IsIndoor: new(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if before.SubType != nil || before.IsIndoor || after.SubType == nil || *after.SubType != "treadmill" ||
		!after.IsIndoor || !after.SportTypeIsManual {
		t.Fatal("subtype edit should preserve the before image and apply the indoor sport modifier")
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// Metadata edits only apply modifiers implied by the tuple. Returning
	// to the parsed sport clears the manual flag in the caller's transaction.
	_, err = db.UpdateActivityMetadataTx(ctx, tx, id, user, &model.ActivityUpdate{
		SubType: new("generic"), IsVirtual: new(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := getActivity(ctx, tx, id)
	if err != nil {
		t.Fatal(err)
	}
	if a.SportType != "running" || a.SubType != nil || a.SportTypeIsManual || a.IsVirtual {
		t.Fatal("metadata edit should restore the parsed tuple without changing unrelated modifiers")
	}
}

func TestActivityEditVirtualHeatmapAndGear(t *testing.T) {
	db, user, id := activityEditTestDB(t)
	ctx := context.Background()
	gearID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gear (id, user_id, name, type, scope)
		VALUES ($1, $2, 'Test bike', 'bike', 'bike')`, gearID, user); err != nil {
		t.Fatal(err)
	}
	rawGear, err := json.Marshal(gearID)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(update model.ActivityUpdate) *model.Activity {
		t.Helper()
		a, err := db.UpdateActivity(ctx, id, user, &update)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a := apply(model.ActivityUpdate{IsVirtual: new(true), GearID: rawGear})
	if !a.IsVirtual || !a.ExcludeFromHeatmap || a.GearID == nil || *a.GearID != gearID {
		t.Fatal("expected virtual activity to be excluded from the heatmap and assigned gear")
	}
	_, err = db.UpdateActivity(ctx, id, user, &model.ActivityUpdate{ExcludeFromHeatmap: new(false), GearID: json.RawMessage("null")})
	if !errors.Is(err, ErrVirtualHeatmapRequired) {
		t.Fatalf("virtual heatmap edit: %v", err)
	}
	a = apply(model.ActivityUpdate{IsVirtual: new(false), ExcludeFromHeatmap: new(true)})
	if a.IsVirtual || !a.ExcludeFromHeatmap || a.GearID == nil || *a.GearID != gearID {
		t.Fatal("explicit heatmap exclusion and unchanged assignment should survive clearing virtual")
	}
	if a := apply(model.ActivityUpdate{GearID: json.RawMessage("null")}); a.GearID != nil {
		t.Fatal("explicit null did not clear the gear assignment")
	}
}
