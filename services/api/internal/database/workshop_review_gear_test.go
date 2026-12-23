package database

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestWorkshopConversionKeepsOriginOutOfEquipment(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	owner, origin, other := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO users(id,username,email,email_verified,registration_source)
 VALUES($1,$2,$3,true,'test')`, owner, "test-"+owner[:8], owner+"@example.net"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.Background(), "DELETE FROM users WHERE id=$1", owner); err != nil {
			t.Error(err)
		}
	})
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gear(id,user_id,name,type,scope,review_status,status,is_retired,garmin_gear_id,total_distance_m)
 VALUES($1,$2,'Chain','bike.chain','bike','converted','retired',true,'source',84000),
 ($3,$2,'Chain B','bike.chain','bike','confirmed','retired',true,null,0)`, origin, owner, other); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"", "retired"} {
		items, err := db.ListGear(ctx, owner, status)
		if err != nil || len(items) != 1 || items[0].ID != other {
			t.Fatalf("status %q: %+v %v", status, items, err)
		}
	}
	if item, err := db.GetGear(ctx, origin); err != nil || item != nil {
		t.Fatalf("old gear returned: %+v %v", item, err)
	}
	if items, err := db.FindGearByName(ctx, owner, "Chain"); err != nil || len(items) > 0 {
		t.Fatalf("name candidates: %+v %v", items, err)
	}
	if pairs, err := db.FindGearDuplicates(ctx, owner); err != nil || len(pairs) > 0 {
		t.Fatalf("duplicate candidates: %+v %v", pairs, err)
	}
	if ok, err := db.GearOwnedBy(ctx, origin, owner); err != nil || ok {
		t.Fatalf("ownership %v: %v", ok, err)
	}
	if err := db.VerifyGearOwnership(ctx, origin, owner); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("editable gear: %v", err)
	}
	if item, err := db.UpdateGear(ctx, origin, &model.GearUpdate{Name: new("Changed")}); err != nil || item != nil {
		t.Fatalf("legacy edit: %+v %v", item, err)
	}
	if _, err := db.UpdateGearReviewStatus(ctx, origin, owner, "confirmed"); !errors.Is(err, ErrGearNotFound) {
		t.Fatalf("review: %v", err)
	}
	if err := db.UpdateGearStatus(ctx, origin, owner, "active"); !errors.Is(err, ErrGearNotFound) {
		t.Fatalf("status: %v", err)
	}
	if _, err := db.DeleteGear(ctx, owner, origin); !errors.Is(err, ErrGearNotFound) {
		t.Fatalf("delete: %v", err)
	}
	if err := mergeGearNow(ctx, db, owner, other, origin); !errors.Is(err, ErrGearNotFound) {
		t.Fatalf("merge: %v", err)
	}
	if _, err := db.InsertGearDocument(ctx, &model.GearDocument{UserID: owner, GearID: &origin, DocType: "invoice", OriginalFilename: "Receipt", ContentType: "application/pdf", FileSizeBytes: 100}); !errors.Is(err, ErrGearNotFound) {
		t.Fatalf("attach document: %v", err)
	}
	if _, err := db.CreateBikeSetup(ctx, origin, &model.BikeSetupCreate{Name: "Setup"}); !errors.Is(err, ErrGearNotFound) {
		t.Fatalf("attach setup: %v", err)
	}
	if id, state, err := db.GarminGear(ctx, owner, "source"); err != nil || state != GarminGearConverted || id != "" {
		t.Fatalf("external origin: %q %v %v", id, state, err)
	}
	if ids, err := db.GearIDsByName(ctx, owner, "", "Chain"); err != nil || slices.Contains(ids, origin) {
		t.Fatalf("named import: %v %v", ids, err)
	}
	if err := db.RefreshDirectGearUsage(ctx, owner, []string{origin}); err != nil {
		t.Fatal(err)
	}
	var retained bool
	if err := db.Pool.QueryRow(ctx, `SELECT review_status='converted' AND total_distance_m=84000 AND name='Chain'
 FROM gear WHERE user_id=$1 AND id=$2`, owner, origin).Scan(&retained); err != nil || !retained {
		t.Fatalf("provenance changed: %v", err)
	}
}
