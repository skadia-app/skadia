package database

import (
	"errors"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestGearComponentDates(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	id := insertGearForUsageTest(t, db, owner, "Road")
	_, err := db.Pool.Exec(ctx, `INSERT INTO gear_components(gear_id,name,type,purchase_date,installed_at,removed_at)
		VALUES ($1,'Wheel','wheel','2025-03-30','2025-10-26 02:15:00.123456+02','2025-10-26 02:15:00+01')`, id)
	if err != nil {
		t.Fatal(err)
	}
	g, err := db.GetGear(ctx, id)
	if err != nil || g == nil || len(g.Components) != 1 {
		t.Fatalf("read dated component: %+v %v", g, err)
	}
	c := g.Components[0]
	if c.PurchaseDate == nil || *c.PurchaseDate != "2025-03-30" ||
		c.InstalledAt == nil || *c.InstalledAt != "2025-10-26T00:15:00.123456Z" ||
		c.RemovedAt == nil || *c.RemovedAt != "2025-10-26T01:15:00Z" {
		t.Fatalf("wrong purchase date or mounting interval: %+v", c)
	}
}

func TestGearComponentInfiniteDatesReadAsUnknown(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	id := insertGearForUsageTest(t, db, owner, "Road")
	_, err := db.Pool.Exec(ctx, `INSERT INTO gear_components(gear_id,name,type,purchase_date,installed_at,removed_at)
		VALUES ($1,'Wheel','wheel','infinity','-infinity','infinity')`, id)
	if err != nil {
		t.Fatal(err)
	}
	g, err := db.GetGear(ctx, id)
	if err != nil || g == nil || len(g.Components) != 1 {
		t.Fatalf("read component with infinite dates: %+v %v", g, err)
	}
	c := g.Components[0]
	if c.PurchaseDate != nil || c.InstalledAt != nil || c.RemovedAt != nil {
		t.Fatalf("infinite dates must read as unknown: %+v", c)
	}
}

func TestValidatePurchaseDate(t *testing.T) {
	str := func(s string) *string { return &s }
	for _, ok := range []*string{nil, str("2025-03-30"), str("2024-02-29")} {
		if err := ValidatePurchaseDate(ok); err != nil {
			t.Errorf("ValidatePurchaseDate(%v) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"infinity", "-infinity", "", "2025-02-30", "0000-01-01", "2025-03-30T00:00:00Z", "yesterday"} {
		if err := ValidatePurchaseDate(&bad); !errors.Is(err, ErrInvalidPurchaseDate) {
			t.Errorf("ValidatePurchaseDate(%q) = %v, want ErrInvalidPurchaseDate", bad, err)
		}
	}
}

func TestComponentWritesRejectNonFinitePurchaseDates(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	id := insertGearForUsageTest(t, db, owner, "Road")
	bad, good := "infinity", "2025-03-30"

	if _, err := db.CreateComponent(ctx, id, &model.GearComponentCreate{Name: "Wheel", Type: "wheel", PurchaseDate: &bad}); !errors.Is(err, ErrInvalidPurchaseDate) {
		t.Fatalf("CreateComponent infinity: %v", err)
	}
	c, err := db.CreateComponent(ctx, id, &model.GearComponentCreate{Name: "Wheel", Type: "wheel", PurchaseDate: &good})
	if err != nil || c.PurchaseDate == nil || *c.PurchaseDate != good {
		t.Fatalf("CreateComponent valid date: %+v %v", c, err)
	}
	if _, err := db.UpdateComponent(ctx, c.ID, nil, nil, nil, nil, nil, nil, nil, &bad, nil, nil, nil); !errors.Is(err, ErrInvalidPurchaseDate) {
		t.Fatalf("UpdateComponent infinity: %v", err)
	}
	if _, err := db.SwapGearComponent(ctx, owner, id, "wheel", nil, &model.GearComponentCreate{Name: "Wheel 2", Type: "wheel", PurchaseDate: &bad}, nil, nil); !errors.Is(err, ErrInvalidPurchaseDate) {
		t.Fatalf("SwapGearComponent infinity: %v", err)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := db.ApplyGearComponents(ctx, tx, id, owner, []model.GearComponentInput{{Name: "Wheel 3", Type: "wheel", PurchaseDate: &bad}}); !errors.Is(err, ErrInvalidPurchaseDate) {
		t.Fatalf("ApplyGearComponents infinity: %v", err)
	}
	var n int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM gear_components WHERE gear_id = $1`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("components after rejected writes = %d (%v), want 1", n, err)
	}
}
