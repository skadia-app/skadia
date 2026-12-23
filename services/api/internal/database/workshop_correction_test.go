package database

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

// workshopSwapTest records a bike whose first chain was swapped for a second
// one, with one 30 km ride every other day.
type workshopSwapTest struct {
	workshopMergeTest
	start         time.Time
	bike          string
	first, second string
}

func (x workshopSwapTest) day(n int) time.Time { return x.start.AddDate(0, 0, n) }

func newWorkshopSwapTest(t *testing.T) workshopSwapTest {
	db, owner := gearTestDB(t)
	x := workshopSwapTest{workshopMergeTest: workshopMergeTest{t, db, owner}, start: time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -40)}
	r := x.commit(
		WorkshopChange{Kind: "takeover", At: x.start, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
		WorkshopChange{Kind: "create", At: x.start, Order: 1, Target: WorkshopRef{Kind: "gear", LocalRef: "bike"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.road","templateKey":"bike","name":"Bike"}}`)},
		WorkshopChange{Kind: "status", At: x.start, Order: 2, Target: WorkshopRef{Kind: "gear", LocalRef: "bike"}, Data: json.RawMessage(`{"state":"active"}`)},
		WorkshopChange{Kind: "create", At: x.start, Order: 3, Target: WorkshopRef{Kind: "part", LocalRef: "first"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"First chain"}}`)},
		WorkshopChange{Kind: "create", At: x.start, Order: 4, Target: WorkshopRef{Kind: "part", LocalRef: "second"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Second chain"}}`)},
		WorkshopChange{Kind: "move", At: x.day(10), Order: 5, Target: WorkshopRef{Kind: "part", LocalRef: "first"}, Data: json.RawMessage(`{"moves":[{"partId":"first","gearId":"bike","slot":"chain"}]}`)},
		WorkshopChange{Kind: "move", At: x.day(20), Order: 6, Target: WorkshopRef{Kind: "part", LocalRef: "second"}, Data: json.RawMessage(`{"moves":[{"partId":"first"},{"partId":"second","gearId":"bike","slot":"chain"}]}`)},
	)
	x.bike, x.first, x.second = r.References["bike"].ID, r.References["first"].ID, r.References["second"].ID
	for n := 1; n < 40; n += 2 {
		id := uuid.NewString()
		x.run(`INSERT INTO activities(id,user_id,sport_type,started_at,distance_m,moving_time_s,is_group_secondary) VALUES($1,$2,'cycling',$3,30000,3600,false)`, id, owner, x.day(n).Add(8*time.Hour))
		x.run(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'primary','user')`, owner, id, x.bike)
	}
	return x
}

func (x workshopSwapTest) preview(r WorkshopRequest) WorkshopPreview {
	x.t.Helper()
	p, err := x.db.PreviewWorkshop(x.t.Context(), x.owner, r)
	if err != nil {
		x.t.Fatal(err)
	}
	return p
}
