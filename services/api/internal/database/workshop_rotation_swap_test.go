package database

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The older swap endpoint keeps working after the switch: it reads the group
// from the journal, not from the tables that stopped changing at the switch.
func TestSwapGearChainFollowsTheJournal(t *testing.T) {
	db, _ := gearTestDB(t)
	f := newTakeoverFixture(t, db)
	first := insertComponentForUsageTest(t, db, f.gear, "Chain A")
	second := insertComponentForUsageTest(t, db, f.gear, "Chain B")
	f.exec(t, `UPDATE gear SET attributes='{"bike.speeds":12,"bike.drivetrain_type":"chain_derailleur"}' WHERE id=$1`, f.gear)
	f.exec(t, `UPDATE gear_components SET type_key='bike.chain',attributes='{"bike.speeds":12}' WHERE gear_id=$1`, f.gear)
	if _, err := db.CreateChainRotation(t.Context(), f.owner, f.gear, &ChainRotationGroupCreate{
		Name: "Road", SwapIntervalHM: new(8000.), ComponentIDs: []string{first, second},
	}); err != nil {
		t.Fatal(err)
	}
	mounted := func(g *model.ChainRotationGroup, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if *g.SwapIntervalMetricKey != "elevation_gain_m" || *g.SwapIntervalValue != 8000 {
			t.Fatalf("interval %+v", g)
		}
		active := ""
		for _, m := range g.Members {
			if m.IsActive {
				if active != "" {
					t.Fatalf("two mounted members %+v", g.Members)
				}
				active = m.ComponentID
			}
		}
		return active
	}
	if got := mounted(db.SwapGearChain(t.Context(), f.owner, f.gear)); got != second {
		t.Fatalf("before the switch %q", got)
	}
	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	for _, want := range []string{first, second} {
		if got := mounted(db.SwapGearChain(t.Context(), f.owner, f.gear)); got != want {
			t.Fatalf("after the switch %q, want %q", got, want)
		}
	}
}
