package database

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/google/uuid"

	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestPlanRecordedGear(t *testing.T) {
	item := func(id, gearType string, change ...func(*recordedItem)) recordedItem {
		i := recordedItem{state: workshop.StatusActive}
		i.ID, i.Type = id, gearType
		i.SportPredicates = gearpkg.EffectiveSportPredicates(nil, gearType, nil)
		for _, c := range change {
			c(&i)
		}
		return i
	}
	is := func(state string) func(*recordedItem) { return func(i *recordedItem) { i.state = state } }
	removed := func(i *recordedItem) { i.removed = true }
	assigned := func(i *recordedItem) { i.assigned = true }
	elsewhere := func(i *recordedItem) { i.elsewhere = true }
	proposed := func(i *recordedItem) { i.proposed = true }
	open := func(i *recordedItem) { i.candidate = true }
	unknown, stored, retired := is(workshop.StatusUnknown), is(workshop.StatusStored), is(workshop.StatusRetired)
	for name, tc := range map[string]struct {
		step       recordedGearStep
		items      []recordedItem
		hasPrimary bool
		primary    string
		secondary  []plannedGear
		proposals  []plannedGear
		inactive   bool
	}{
		"nothing recorded":         {},
		"one item":                 {items: []recordedItem{item("bike", "bike")}, primary: "bike"},
		"bike before shoes":        {items: []recordedItem{item("shoes", "shoes"), item("bike", "bike")}, primary: "bike", secondary: []plannedGear{{"shoes", "worn"}, {"bike", "additional"}}},
		"unknown items":            {items: []recordedItem{item("shoes", "shoes", unknown), item("bike", "bike", unknown)}, proposals: []plannedGear{{"shoes", "worn"}, {"bike", "primary"}}},
		"best match waits":         {items: []recordedItem{item("bike", "bike", unknown), item("spare", "bike")}, secondary: []plannedGear{{"spare", "additional"}}, proposals: []plannedGear{{"bike", "primary"}}},
		"open proposal waits":      {items: []recordedItem{item("bike", "bike", proposed), item("shoes", "shoes")}, secondary: []plannedGear{{"shoes", "worn"}}},
		"removed bike":             {items: []recordedItem{item("bike", "bike", removed), item("shoes", "shoes")}, secondary: []plannedGear{{"shoes", "worn"}}},
		"stored bike":              {items: []recordedItem{item("bike", "bike", stored), item("spare", "bike")}, primary: "spare", secondary: []plannedGear{{"spare", "additional"}}, inactive: true},
		"retired shoes":            {items: []recordedItem{item("bike", "bike"), item("shoes", "shoes", retired)}, primary: "bike", secondary: []plannedGear{{"bike", "additional"}}, inactive: true},
		"stored but assigned":      {items: []recordedItem{item("bike", "bike", stored, assigned)}, primary: "bike"},
		"removed and stored":       {items: []recordedItem{item("bike", "bike", stored, removed)}},
		"on the recording":         {items: []recordedItem{item("bike", "bike", elsewhere), item("shoes", "shoes")}, secondary: []plannedGear{{"shoes", "worn"}}},
		"covered bike before skis": {items: []recordedItem{item("bike", "bike", elsewhere), item("skis", "ski")}, secondary: []plannedGear{{"skis", "additional"}}},
		"covered bike before unknown skis": {items: []recordedItem{item("bike", "bike", elsewhere), item("skis", "ski", unknown)},
			proposals: []plannedGear{{"skis", "additional"}}},
		"covered and retired bike": {items: []recordedItem{item("bike", "bike", elsewhere, retired), item("spare", "bike")}, secondary: []plannedGear{{"spare", "additional"}}},
		"retired bike before skis": {items: []recordedItem{item("bike", "bike", retired), item("skis", "ski")}, secondary: []plannedGear{{"skis", "additional"}}, inactive: true},
		"covered replacement": {items: []recordedItem{item("bike", "bike", retired), item("spare", "bike", elsewhere), item("third", "bike")},
			secondary: []plannedGear{{"third", "additional"}}, inactive: true},
		"unknown next to primary": {items: []recordedItem{item("bike", "bike", unknown), item("shoes", "shoes", unknown)}, hasPrimary: true,
			proposals: []plannedGear{{"bike", "additional"}, {"shoes", "worn"}}},
		"only item, other primary": {items: []recordedItem{item("bike", "bike", unknown)}, hasPrimary: true},
		"choice of two bikes": {step: offerOpenGear, items: []recordedItem{item("first", "bike", open), item("second", "bike", open, unknown)},
			proposals: []plannedGear{{"first", "primary"}, {"second", "primary"}}},
		"choice settled by a rule": {step: offerOpenGear, hasPrimary: true, items: []recordedItem{item("first", "bike", open), item("second", "bike", open)}},
		"open shoes next to bike": {step: offerOpenGear, hasPrimary: true, items: []recordedItem{item("bike", "bike", assigned), item("shoes", "shoes", open)},
			proposals: []plannedGear{{"shoes", "worn"}}},
		"known activity": {step: offerAllGear, items: []recordedItem{item("bike", "bike"), item("spare", "bike"), item("shoes", "shoes", assigned)},
			proposals: []plannedGear{{"bike", "primary"}, {"spare", "additional"}}},
		"known activity, bike removed": {step: offerAllGear, items: []recordedItem{item("bike", "bike", removed), item("helmet", "helmet")},
			proposals: []plannedGear{{"helmet", "worn"}}},
	} {
		got := planRecordedGear(tc.items, tc.hasPrimary, tc.step, "cycling", "road", sport.ModifierValues{})
		if got.primary != tc.primary || !slices.Equal(got.secondary, tc.secondary) || !slices.Equal(got.proposals, tc.proposals) || got.inactive != tc.inactive {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// Any bike covers a ride, but only a bike does. Worn gear covers its own type,
// and only if the user chose it.
func TestUsedGearStandsFor(t *testing.T) {
	for _, tc := range []struct {
		used   string
		chosen bool
		named  string
		want   bool
	}{
		{"bike", false, "bike.road", true},
		{"bike.mtb.enduro", false, "bike.gravel", true},
		{"bike", true, "ski", false},
		{"ski", true, "bike", false},
		{"bike.consumable.brake_pads", true, "bike", false},
		{"bike", true, "shoes", false},
		{"shoes.running", true, "shoes.running", true},
		{"shoes.running", false, "shoes.running", false},
		{"shoes.running", true, "shoes.cycling", false},
		{"shoes", true, "shoes.running", false},
	} {
		if got := (usedGear{Type: tc.used, Chosen: tc.chosen}).standsFor(tc.named); got != tc.want {
			t.Errorf("%s (chosen %t) for %s = %t, want %t", tc.used, tc.chosen, tc.named, got, tc.want)
		}
	}
}

// What a source names is covered by, or replaced with, gear of the same kind only.
func TestComparablePrimaryGear(t *testing.T) {
	for _, tc := range []struct {
		one, other string
		want       bool
	}{
		{"bike", "bike.road", true},
		{"bike.mtb.enduro", "bike.gravel", true},
		{"bike", "ski", false},
		{"shoes", "shoes.running", true},
		{"shoes", "helmet", false},
		{"bike", "shoes", false},
	} {
		if got, back := comparablePrimaryGear(tc.one, tc.other), comparablePrimaryGear(tc.other, tc.one); got != tc.want || back != tc.want {
			t.Errorf("%s and %s = %t, %t, want %t", tc.one, tc.other, got, back, tc.want)
		}
	}
}

// Several items of one activity can be confirmed at once. The first one for
// the primary role keeps it.
func TestWorkshopConfirmsSeveralItems(t *testing.T) {
	x := newWorkshopSwapTest(t)
	other := x.commit(
		WorkshopChange{Kind: "create", At: x.day(0), Target: WorkshopRef{Kind: "gear", LocalRef: "other"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.road","name":"Other"}}`)},
		WorkshopChange{Kind: "status", At: x.day(0), Order: 1, Target: WorkshopRef{Kind: "gear", LocalRef: "other"}, Data: json.RawMessage(`{"state":"active"}`)},
	).References["other"].ID
	ride := func(n int) string {
		id := uuid.NewString()
		x.run(`INSERT INTO activities(id,user_id,sport_type,started_at,distance_m) VALUES($1,$2,'cycling',$3,20000)`, id, x.owner, x.day(n))
		if _, err := x.db.OfferRecordedGear(t.Context(), x.owner, id, RecordedGear{Candidates: []string{x.bike, other}}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	review := func(activity, gear, decision string, order int64) WorkshopChange {
		data, _ := json.Marshal(map[string]any{"review": map[string]string{"activityId": activity, "decision": decision}})
		return WorkshopChange{Kind: "assignmentReview", At: x.day(39), Order: order, Target: WorkshopRef{Kind: "gear", ID: gear}, Data: data}
	}
	both, one := ride(2), ride(4)
	// Merging recordings can leave an entry for gear that is also proposed.
	x.run(`INSERT INTO activity_gear_removals(activity_id,gear_id) SELECT activity_id,gear_id FROM workshop_assignment_reviews WHERE user_id=$1`, x.owner)
	x.commit(review(both, other, "approve", 1), review(both, x.bike, "approve", 2), review(one, x.bike, "approve", 3))
	assertGearRoles(t, x.db, x.owner, both, map[string]string{other: "primary", x.bike: "additional"})
	assertGearRoles(t, x.db, x.owner, one, map[string]string{x.bike: "primary"})
	x.commit(review(one, other, "approve", 1))
	assertGearRoles(t, x.db, x.owner, one, map[string]string{x.bike: "primary", other: "additional"})
	var removed int
	if err := x.db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM activity_gear_removals WHERE activity_id=ANY($1::uuid[])`, []string{both, one}).Scan(&removed); err != nil || removed != 0 {
		t.Fatalf("%d confirmed items still count as taken off, %v", removed, err)
	}
	stored, err := x.db.GetGear(t.Context(), other)
	if err != nil || stored.TotalDistanceM != 40000 {
		t.Fatalf("usage %v, %v", stored.TotalDistanceM, err)
	}

	// Gear chosen by hand answers the question about the primary gear. Taking
	// it off again brings no proposal back.
	manual := ride(6)
	if _, err := x.db.SetActivityPrimaryGear(t.Context(), x.owner, manual, x.bike); err != nil {
		t.Fatal(err)
	}
	rows, err := x.db.ListActivityGearAssignments(t.Context(), x.owner, manual)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%+v, %v", rows, err)
	}
	if err := x.db.RemoveActivityGearAssignment(t.Context(), x.owner, manual, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	var open int
	if err := x.db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM workshop_assignment_reviews WHERE activity_id=$1`, manual).Scan(&open); err != nil || open != 0 {
		t.Fatalf("%d proposals, %v", open, err)
	}
}
