package database

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestWorkshopGearSummaryCountsSessionsAndRolesOnce(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	shoes := insertGearForUsageTest(t, db, f.owner, "Race shoes")
	f.exec(t, `UPDATE gear SET type='shoes' WHERE id=$1`, shoes)

	// One session on two gear items: the bike carries the parent and two legs.
	parent := insertActivityForUsageTest(t, db, f.owner, f.gear, 50000, 6000, 7000, 500, 500)
	for _, leg := range []struct {
		gear     string
		distance float64
	}{{f.gear, 20000}, {f.gear, 18000}, {shoes, 10000}} {
		id := insertActivityForUsageTest(t, db, f.owner, leg.gear, leg.distance, 1800, 2000, 100, 50)
		f.exec(t, `UPDATE activities SET parent_id=$2 WHERE id=$1`, id, parent)
	}
	f.exec(t, `UPDATE activities SET timer_time_s=elapsed_time_s WHERE user_id=$1`, f.owner)
	// A further role on the first ride adds nothing.
	f.exec(t, `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'secondary','user')`, f.owner, f.activity, shoes)

	recorded, err := db.GetGearSummary(t.Context(), f.owner, GearSummaryFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if recorded.ActivityCount != 5 || recorded.TotalDistanceM != 110000 {
		t.Fatalf("account without a journal: %+v", recorded)
	}

	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	bike, today := "bike", time.Now().UTC().Add(24*time.Hour).Format(time.DateOnly)
	for _, tc := range []struct {
		name   string
		filter GearSummaryFilter
		want   GearSummary
	}{
		{"all", GearSummaryFilter{}, GearSummary{TotalDistanceM: 60000, TotalMovingTimeS: 5460, TotalTimeS: 6090, TotalElevationGainM: 325, TotalElevationLossM: 170, ActivityCount: 2, GearCount: 2}},
		{"type", GearSummaryFilter{TypeKey: &bike}, GearSummary{TotalDistanceM: 50000, TotalMovingTimeS: 3660, TotalTimeS: 4090, TotalElevationGainM: 225, TotalElevationLossM: 120, ActivityCount: 2, GearCount: 1}},
		{"later", GearSummaryFilter{Since: &today}, GearSummary{}},
	} {
		got, err := db.GetGearSummary(t.Context(), f.owner, tc.filter)
		if err != nil {
			t.Fatal(err)
		}
		if *got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, *got, tc.want)
		}
	}
}

func TestWorkshopComponentHistoryFollowsTheJournal(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	chain := insertComponentForUsageTest(t, db, f.gear, "Chain")
	assignment := uuid.NewString()
	f.exec(t, `UPDATE gear_components SET installed_at=date_trunc('second',now())-interval '10 days' WHERE id=$1`, chain)
	f.exec(t, `INSERT INTO component_assignments(id,component_id,gear_id,installed_at,notes)
 SELECT $2,id,gear_id,installed_at,'waxed' FROM gear_components WHERE id=$1`, chain, assignment)
	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	view, err := db.WorkshopView(t.Context(), f.owner, WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	commitWorkshopTest(t, db, f.owner, WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []WorkshopChange{
		{Kind: "move", At: time.Now().UTC(), Target: WorkshopRef{Kind: "part", ID: chain}, Data: json.RawMessage(`{"moves":[{"partId":"` + chain + `"}]}`)}}})
	other := insertTestUser(t, db)
	if foreign, err := db.GetComponentHistory(t.Context(), other, chain); err != nil || len(foreign) != 0 {
		t.Fatalf("another account reads %+v, %v", foreign, err)
	}
	history, err := db.GetComponentHistory(t.Context(), f.owner, chain)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 {
		t.Fatalf("history: %+v", history)
	}
	got := history[0]
	if got.ID != assignment || got.Notes == nil || *got.Notes != "waxed" || got.GearID != f.gear {
		t.Errorf("recorded assignment lost: %+v", got)
	}
	if got.RemovedAt == nil || got.DistanceM != 12000 || got.MovingTimeS != 60 || got.ActivitiesCount != 1 {
		t.Errorf("mounting does not follow the journal: %+v", got)
	}
}
