package database

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestGearDuplicateNames(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"Tour bike", "tour-bike", true},
		{"E-Bike", "Ebike", true},
		{"Commuter bike", "Comuter bike", true},
		{"Road 2", "road-2", true},
		{"Road 2", "Road 3", false},
		{"Road", "Road 2", false},
		{"Race 2024", "Race 2025", false},
		{"Wheels A", "Wheels B", false},
		{"Shoes I", "Shoes II", false},
		{"Trail blue", "Trail grey", false},
		{"Tour bike", "Tour bike green", false},
		{"!", "?", false},
	} {
		if got := alikeGearNames(c.a, c.b); got != c.want {
			t.Errorf("%q and %q alike = %v, want %v", c.a, c.b, got, c.want)
		}
		if alikeGearNames(c.b, c.a) != c.want {
			t.Errorf("%q and %q depend on their order", c.a, c.b)
		}
	}
}

func TestGearDuplicateFacts(t *testing.T) {
	base := gearCandidate{Name: "Trail shoes", Type: "shoes", Scope: "body", Brand: "Brand A"}
	same := base
	same.Brand, same.Model = "brand a", "Model 1"
	if !base.mayBe(same) {
		t.Error("a missing model contradicts nothing")
	}
	for name, change := range map[string]func(*gearCandidate){
		"type":          func(g *gearCandidate) { g.Type = "bike" },
		"brand":         func(g *gearCandidate) { g.Brand = "Brand B" },
		"provider id":   func(g *gearCandidate) { g.ProviderID = "two" },
		"purchase date": func(g *gearCandidate) { g.PurchaseDate = "2025-02-01" },
		"attribute":     func(g *gearCandidate) { g.Attributes = map[string]json.RawMessage{"size": []byte(`"44"`)} },
	} {
		a, b := base, base
		a.ProviderID, a.PurchaseDate, a.Attributes = "one", "2025-01-01", map[string]json.RawMessage{"size": []byte(`"43"`)}
		change(&b)
		if a.mayBe(b) {
			t.Errorf("a different %s has to tell the items apart", name)
		}
	}
}

// TestDistinctGear keeps a suggested pair apart, whatever the order of the
// items and their later names, until the decision is withdrawn.
func TestDistinctGear(t *testing.T) {
	db, owner := gearTestDB(t)
	_, other := gearTestDB(t)
	ctx := t.Context()
	a, b := gearMergeCreateGear(t, db, owner, "City bike"), gearMergeCreateGear(t, db, owner, "City-Bike")
	foreign := gearMergeCreateGear(t, db, other, "City bike")
	expect := func(step string, suggested, kept int) {
		t.Helper()
		pairs, err := db.FindGearDuplicates(ctx, owner)
		if err != nil || len(pairs) != suggested {
			t.Fatalf("%s: suggestions %v, %v", step, pairs, err)
		}
		list, err := db.ListDistinctGear(ctx, owner)
		if err != nil || len(list) != kept || kept == 1 && list[0].GearIDs != gearPair(a, b) {
			t.Fatalf("%s: kept pairs %v, %v", step, list, err)
		}
	}
	set := func(x, y string, distinct bool) {
		t.Helper()
		if err := db.SetGearDistinct(ctx, owner, x, y, distinct); err != nil {
			t.Fatal(err)
		}
	}
	expect("at first", 1, 0)
	set(a, b, true)
	set(b, a, true)
	expect("kept apart", 0, 1)
	if _, err := db.UpdateGear(ctx, b, &model.GearUpdate{Name: new("City bike")}); err != nil {
		t.Fatal(err)
	}
	expect("after renaming", 0, 1)
	if err := db.SetGearDistinct(ctx, owner, a, foreign, true); !errors.Is(err, ErrGearNotFound) {
		t.Fatalf("other account's item: %v", err)
	}
	if err := db.SetGearDistinct(ctx, owner, a, a, true); !errors.Is(err, ErrGearMergeSelf) {
		t.Fatalf("one item twice: %v", err)
	}
	if list, err := db.ListDistinctGear(ctx, other); err != nil || len(list) != 0 {
		t.Fatalf("other account sees %v, %v", list, err)
	}
	set(b, a, false)
	expect("withdrawn", 1, 0)

	// The date entered with the equipment counts before the one of its price.
	dates := func(id, purchased, priced string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `UPDATE gear SET purchased_at=NULLIF($2,'')::date, purchase_date=NULLIF($3,'')::date WHERE id=$1`, id, purchased, priced); err != nil {
			t.Fatal(err)
		}
	}
	dates(a, "2024-03-01", "")
	dates(b, "2025-06-01", "")
	expect("bought on other days", 0, 0)
	dates(b, "", "2025-06-01")
	expect("only the price dates one", 0, 0)
	dates(b, "2024-03-01", "2025-06-01")
	expect("bought on the same day", 1, 0)

	failed, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.FindGearDuplicates(failed, owner); err == nil {
		t.Error("a failed search looks like no duplicates")
	}
}
