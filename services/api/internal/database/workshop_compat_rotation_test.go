package database

import (
	"errors"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func rotationMembers(g *model.ChainRotationGroup) (ids []string, active string) {
	for _, m := range g.Members {
		ids = append(ids, m.ComponentID)
		if m.IsActive {
			active = m.ComponentID
		}
	}
	return ids, active
}

// A rotation created, changed and deleted through the older endpoints lives
// in the workshop, whether the takeover imported it or not.
func TestWorkshopCompatChainRotation(t *testing.T) {
	db, _ := gearTestDB(t)
	f := newTakeoverFixture(t, db)
	ctx := t.Context()
	first, second := insertComponentForUsageTest(t, db, f.gear, "Chain A"), insertComponentForUsageTest(t, db, f.gear, "Chain B")
	f.exec(t, `UPDATE gear SET attributes='{"bike.speeds":12,"bike.drivetrain_type":"chain_derailleur"}' WHERE id=$1`, f.gear)
	f.exec(t, `UPDATE gear_components SET type_key='bike.chain',attributes='{"bike.speeds":12}' WHERE gear_id=$1`, f.gear)
	imported, err := db.CreateChainRotation(ctx, f.owner, f.gear, &ChainRotationGroupCreate{Name: "Road", SwapIntervalKM: new(300.), ComponentIDs: []string{first, second}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SwapGearChain(ctx, f.owner, f.gear); err != nil {
		t.Fatal(err)
	}
	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	read := func() *model.ChainRotationGroup {
		t.Helper()
		g, err := db.WorkshopChainRotation(ctx, f.owner, f.gear)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	_, mounted := rotationMembers(read())
	if mounted != second {
		t.Fatalf("mounted %q", mounted)
	}
	create := ChainRotationGroupCreate{Name: "Winter", SwapIntervalKM: new(500.), ComponentIDs: []string{second, first}}
	_, err = db.CreateChainRotation(ctx, f.owner, f.gear, &create)
	wantConflict(t, WorkshopConflictMount, err)

	change := func(id string) {
		t.Helper()
		if err := db.UpdateChainRotation(ctx, f.owner, id, new("Race"), new(400.), nil, nil, nil); err != nil {
			t.Fatalf("update: %v", err)
		}
		if g := read(); g.ID != id || g.Name != "Race" || g.SwapIntervalKM == nil || *g.SwapIntervalKM != 400 || len(g.Members) != 2 {
			t.Fatalf("updated group: %+v", g)
		}
		before := f.operations(t)
		if err := db.UpdateChainRotation(ctx, f.owner, id, nil, new(400.), nil, new("distance_m"), new(400000.)); err != nil || f.operations(t) != before {
			t.Fatalf("an unchanged group records nothing: %v", err)
		}
		wantConflict(t, WorkshopConflictLimit, db.UpdateChainRotation(ctx, f.owner, id, nil, new(400.), new(5000.), nil, nil))
		other := insertTestUser(t, db)
		if err := db.UpdateChainRotation(ctx, other, id, new("Mine"), nil, nil, nil, nil); !errors.Is(err, ErrChainRotationNotFound) {
			t.Fatalf("group of another account: %v", err)
		}
		if err := db.DeleteChainRotation(ctx, other, id); !errors.Is(err, ErrChainRotationNotFound) {
			t.Fatalf("delete for another account: %v", err)
		}
		if err := db.DeleteChainRotation(ctx, f.owner, id); err != nil {
			t.Fatalf("delete: %v", err)
		}
		if g := read(); g != nil {
			t.Fatalf("group left: %+v", g)
		}
		if f.place(t, mounted).GearID != f.gear {
			t.Fatal("the mounted member left the gear")
		}
	}
	change(imported.ID)

	created, err := db.CreateChainRotation(ctx, f.owner, f.gear, &create)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if ids, active := rotationMembers(created); created.Name != "Winter" || !slices.Equal(ids, create.ComponentIDs) || active != mounted || *created.SwapIntervalKM != 500 {
		t.Fatalf("created group: %+v", created)
	}
	if got := f.state(t, workshopPart(mounted)); got != workshop.StatusMounted {
		t.Fatalf("mounted member is %q", got)
	}
	change(created.ID)

	foreign := insertComponentForUsageTest(t, db, insertGearForUsageTest(t, db, insertTestUser(t, db), "Road"), "Chain")
	for _, ids := range [][]string{{first, foreign}, {first, first}} {
		if _, err := db.CreateChainRotation(ctx, f.owner, f.gear, &ChainRotationGroupCreate{Name: "X", ComponentIDs: ids}); !errors.Is(err, ErrComponentNotFound) {
			t.Fatalf("members %v: %v", ids, err)
		}
	}
}
