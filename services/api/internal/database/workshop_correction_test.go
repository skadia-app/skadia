package database

import (
	"encoding/json"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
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

func (x workshopSwapTest) mounting(part string, from time.Time, m workshopMountingInput) WorkshopRequest {
	x.t.Helper()
	data, err := json.Marshal(map[string]any{"mounting": m})
	if err != nil {
		x.t.Fatal(err)
	}
	return WorkshopRequest{RequestID: uuid.NewString(), Revision: x.revision(), Changes: []WorkshopChange{
		{Kind: "mounting", At: from, Target: workshopPartRef(part), Data: data}}}
}

func (x workshopSwapTest) preview(r WorkshopRequest) WorkshopPreview {
	x.t.Helper()
	p, err := x.db.PreviewWorkshop(x.t.Context(), x.owner, r)
	if err != nil {
		x.t.Fatal(err)
	}
	return p
}

// mounts returns the whole recorded mountings per part as "from-to" days.
func (x workshopSwapTest) mounts() map[string][][2]time.Time {
	x.t.Helper()
	s, err := loadWorkshopSnapshot(x.t.Context(), x.db.Pool, x.owner)
	if err != nil {
		x.t.Fatal(err)
	}
	out := map[string][][2]time.Time{}
	for _, d := range s.projection.Timeline.Direct {
		out[d.PartID] = append(out[d.PartID], [2]time.Time{d.Start, d.End})
	}
	return out
}

func (x workshopSwapTest) want(want map[string][][2]time.Time) {
	x.t.Helper()
	got := x.mounts()
	if !maps.EqualFunc(got, want, func(a, b [][2]time.Time) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if !a[i][0].Equal(b[i][0]) || !a[i][1].Equal(b[i][1]) {
				return false
			}
		}
		return true
	}) {
		x.t.Fatalf("mounts %v, want %v", got, want)
	}
}

// The swap itself moves: both mountings change with their usage, and nothing
// is appended that a later correction would have to know about.
func TestWorkshopMountingCorrectsSwap(t *testing.T) {
	x := newWorkshopSwapTest(t)
	open := time.Time{}
	r := x.mounting(x.first, x.day(10), workshopMountingInput{Start: x.day(10), GearID: x.bike, Slot: "chain", Until: x.day(16)})
	p := x.preview(r)
	if len(workshopBlockers(p)) != 0 || len(p.Operations) != 1 || p.Operations[0].Kind != "move" || p.Operations[0].Supersedes == "" {
		t.Fatalf("preview %+v", p)
	}
	before, after := p.MountImpact.Before.Effective, p.MountImpact.After.Effective
	if len(before) != 2 || len(after) != 2 || before[0].Activities != 5 || before[0].DistanceM != 150000 || after[0].PartID != x.first ||
		after[0].Activities != 3 || after[0].DistanceM != 90000 || after[0].MovingTimeS != 10800 || after[1].Activities != 12 {
		t.Fatalf("before %+v after %+v", before, after)
	}
	r.Digest = p.Digest
	if _, err := x.db.CommitWorkshop(t.Context(), x.owner, r); err != nil {
		t.Fatal(err)
	}
	x.want(map[string][][2]time.Time{x.first: {{x.day(10), x.day(16)}}, x.second: {{x.day(16), open}}})

	// Only this part: the successor stays, the gap is real.
	r = x.mounting(x.first, x.day(10), workshopMountingInput{Start: x.day(10), GearID: x.bike, Slot: "chain", Until: x.day(12), Separate: true})
	r.Digest = x.preview(r).Digest
	if _, err := x.db.CommitWorkshop(t.Context(), x.owner, r); err != nil {
		t.Fatal(err)
	}
	x.want(map[string][][2]time.Time{x.first: {{x.day(10), x.day(12)}}, x.second: {{x.day(16), open}}})

	// Stating the recorded mounting again is no change.
	same := x.mounting(x.first, x.day(10), workshopMountingInput{Start: x.day(10), GearID: x.bike, Slot: "chain", Until: x.day(12), Separate: true})
	if _, err := x.db.PreviewWorkshop(t.Context(), x.owner, same); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("unchanged mounting: %v", err)
	}
}

// Every recorded mounting that has to yield is a question of its own; without
// an answer nothing is saved.
func TestWorkshopMountingConfirmsOverlap(t *testing.T) {
	x := newWorkshopSwapTest(t)
	r := x.mounting(x.first, x.day(24), workshopMountingInput{GearID: x.bike, Slot: "chain", Until: x.day(28)})
	p := x.preview(r)
	if len(workshopBlockers(p)) == 0 {
		t.Fatalf("no question: %+v", p)
	}
	r.Decisions = map[string]string{}
	for _, issue := range workshopBlockers(p) {
		if issue.Code != workshop.MountingOverlap || issue.Parameters["partId"] != x.second {
			t.Fatalf("issue %+v", issue)
		}
		r.Decisions[issue.Key] = "confirm"
	}
	open := r
	open.Decisions, open.Digest = nil, p.Digest
	if _, err := x.db.CommitWorkshop(t.Context(), x.owner, open); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("saved without confirmation: %v", err)
	}
	if p = x.preview(r); len(workshopBlockers(p)) != 0 {
		t.Fatalf("still open: %+v", p.Issues)
	}
	r.Digest = p.Digest
	if _, err := x.db.CommitWorkshop(t.Context(), x.owner, r); err != nil {
		t.Fatal(err)
	}
	if got := x.mounts()[x.first]; len(got) != 2 || !got[1][0].Equal(x.day(24)) || !got[1][1].Equal(x.day(28)) {
		t.Fatalf("mounts %v", got)
	}
	wrong := x.mounting(x.first, x.day(10), workshopMountingInput{Start: x.day(10), GearID: x.bike, Slot: "chain", Until: x.day(15)})
	wrong.Decisions = map[string]string{"mountOverlap:unknown": "confirm"}
	if _, err := x.db.PreviewWorkshop(t.Context(), x.owner, wrong); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("unknown answer: %v", err)
	}
}

// Type and mounting are stated in one step. The type also reaches later
// edits that repeat the old one, with their other details.
func TestWorkshopMountingWithType(t *testing.T) {
	x := newWorkshopSwapTest(t)
	part := WorkshopRef{Kind: "part", LocalRef: "part"}
	created := x.commit(
		WorkshopChange{Kind: "create", At: x.day(30), Target: part, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Old saddle","condition":"used","notes":"old"}}`)},
	).References["part"].ID
	x.commit(WorkshopChange{Kind: "edit", At: x.day(35), Target: workshopPartRef(created), Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Saddle 143","condition":"used"}}`)})
	r := x.mounting(created, x.day(5), workshopMountingInput{GearID: x.bike, Slot: "saddle"})
	r.Changes[0].Order = 1
	r.Changes = append([]WorkshopChange{{Kind: "retype", At: x.day(3), Target: workshopPartRef(created), Data: json.RawMessage(`{"typeKey":"bike.saddle"}`)}}, r.Changes...)
	p := x.preview(r)
	if len(workshopBlockers(p)) != 0 || len(p.Operations) != 3 {
		t.Fatalf("blockers %+v, operations %d", workshopBlockers(p), len(p.Operations))
	}
	r.Digest = p.Digest
	if _, err := x.db.CommitWorkshop(t.Context(), x.owner, r); err != nil {
		t.Fatal(err)
	}
	s, err := loadWorkshopSnapshot(t.Context(), x.db.Pool, x.owner)
	if err != nil {
		t.Fatal(err)
	}
	for n, name := range map[int]string{4: "Old saddle", 38: "Saddle 143"} {
		if i := s.projection.IdentityAt(workshopPart(created), x.day(n)); i == nil || i.TypeKey != "bike.saddle" || i.Name != name {
			t.Fatalf("day %d: %+v", n, i)
		}
	}
	if item := s.byTarget[workshopPart(created)]; item.TypeKey != "bike.saddle" || item.Name != "Saddle 143" {
		t.Fatalf("item %+v", item)
	}
}

// Equipment, its status and the parts it started with move to one common
// start before anything was recorded; what follows stays as it is.
func TestWorkshopCommonStart(t *testing.T) {
	x := newWorkshopSwapTest(t)
	open := time.Time{}
	saddle := x.commit(WorkshopChange{Kind: "create", At: x.day(0), Target: WorkshopRef{Kind: "part", LocalRef: "saddle"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.saddle","name":"Saddle"}}`)}).References["saddle"].ID
	x.commit(WorkshopChange{Kind: "status", At: x.day(40), Target: WorkshopRef{Kind: "gear", ID: x.bike}, Data: json.RawMessage(`{"state":"stored"}`)})
	at := x.day(-5)
	r := x.mounting(x.first, at, workshopMountingInput{Start: x.day(10), GearID: x.bike, Slot: "chain", Until: x.day(20)})
	bike := WorkshopRef{Kind: "gear", ID: x.bike}
	r.Changes = append([]WorkshopChange{
		{Kind: "retype", At: at, Target: bike, Data: json.RawMessage(`{"typeKey":"bike.gravel"}`)},
		{Kind: "status", At: at, Order: 1, Target: bike, Data: json.RawMessage(`{"state":"active"}`)},
	}, append(r.Changes, x.mounting(saddle, at, workshopMountingInput{GearID: x.bike, Slot: "saddle"}).Changes...)...)
	for i := range r.Changes {
		r.Changes[i].Order = int64(i)
	}
	p := x.preview(r)
	if blockers := workshopBlockers(p); len(blockers) != 0 {
		t.Fatalf("blocked: %+v", blockers)
	}
	r.Digest = p.Digest
	if _, err := x.db.CommitWorkshop(t.Context(), x.owner, r); err != nil {
		t.Fatal(err)
	}
	x.want(map[string][][2]time.Time{x.first: {{at, x.day(20)}}, x.second: {{x.day(20), open}}, saddle: {{at, open}}})
	s, err := loadWorkshopSnapshot(t.Context(), x.db.Pool, x.owner)
	if err != nil {
		t.Fatal(err)
	}
	for n, want := range map[int]string{-5: workshop.StatusActive, 12: workshop.StatusActive, 40: workshop.StatusStored} {
		state, i := s.projection.Lifecycle.AssignmentState(x.bike, x.day(n)), s.projection.IdentityAt(workshop.Target{Kind: workshop.GearTarget, ID: x.bike}, x.day(n))
		if string(state) != want || i == nil || i.TypeKey != "bike.gravel" {
			t.Errorf("day %d: %s %+v", n, state, i)
		}
	}
}

func TestWorkshopMountingOfOtherAccount(t *testing.T) {
	x, foreign := newWorkshopSwapTest(t), newWorkshopSwapTest(t)
	for name, r := range map[string]WorkshopRequest{
		"part":  x.mounting(foreign.first, x.day(5), workshopMountingInput{GearID: x.bike, Slot: "chain"}),
		"gear":  x.mounting(x.first, x.day(5), workshopMountingInput{GearID: foreign.bike, Slot: "chain"}),
		"other": x.mounting(x.first, x.day(5), workshopMountingInput{ParentID: foreign.second}),
		"type": {RequestID: uuid.NewString(), Revision: x.revision(), Changes: []WorkshopChange{
			{Kind: "retype", At: x.day(5), Target: workshopPartRef(foreign.first), Data: json.RawMessage(`{"typeKey":"bike.cassette"}`)}}},
	} {
		if _, err := x.db.PreviewWorkshop(t.Context(), x.owner, r); !errors.Is(err, ErrWorkshopTarget) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Each refused statement names its own reason, so the user learns what to
// correct instead of reading that something is wrong.
func TestWorkshopCorrectionNamesReason(t *testing.T) {
	x := newWorkshopSwapTest(t)
	mounted := workshopMountingInput{Start: x.day(10), GearID: x.bike, Slot: "chain", Until: x.day(16)}
	retype := func(data string) WorkshopRequest {
		return WorkshopRequest{RequestID: uuid.NewString(), Revision: x.revision(), Changes: []WorkshopChange{
			{Kind: "retype", At: x.day(5), Target: workshopPartRef(x.first), Data: json.RawMessage(data)}}}
	}
	named := x.mounting(x.first, x.day(10), mounted)
	named.Changes[0].Target = WorkshopRef{Kind: workshop.PartTarget, LocalRef: "first"}
	overlap := x.mounting(x.first, x.day(24), workshopMountingInput{GearID: x.bike, Slot: "chain", Until: x.day(28)})
	overlap.Decisions = map[string]string{}
	for _, issue := range workshopBlockers(x.preview(x.mounting(x.first, x.day(24), workshopMountingInput{GearID: x.bike, Slot: "chain", Until: x.day(28)}))) {
		overlap.Decisions[issue.Key] = "ignore"
	}
	unknown := mounted
	unknown.Start = x.day(5)
	for name, c := range map[string]struct {
		request WorkshopRequest
		want    string
	}{
		"future":           {x.mounting(x.first, time.Now().Add(time.Hour), mounted), WorkshopInvalidTime},
		"local name":       {named, WorkshopInvalidRequest},
		"no place":         {x.mounting(x.first, x.day(10), workshopMountingInput{Start: x.day(10)}), WorkshopInvalidData},
		"unknown field":    {retype(`{"type":"bike.saddle"}`), WorkshopInvalidData},
		"unknown type":     {retype(`{"typeKey":"bike.unknown"}`), WorkshopInvalidIdentity},
		"unknown mounting": {x.mounting(x.first, x.day(10), unknown), WorkshopInvalidHistory},
		"unknown answer":   {overlap, WorkshopInvalidDecision},
	} {
		_, err := x.db.PreviewWorkshop(t.Context(), x.owner, c.request)
		if invalid, ok := errors.AsType[*WorkshopInvalidError](err); !ok || invalid.Condition != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
}

// A type correction that needs a single journal change works on its own.
func TestWorkshopRetypeAlone(t *testing.T) {
	x := newWorkshopSwapTest(t)
	x.commit(WorkshopChange{Kind: "retype", At: x.day(1), Target: WorkshopRef{Kind: "gear", ID: x.bike}, Data: json.RawMessage(`{"typeKey":"bike.gravel"}`)})
	s, err := loadWorkshopSnapshot(t.Context(), x.db.Pool, x.owner)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.projection.Identities[workshopGear(x.bike)]; got.TypeKey != "bike.gravel" {
		t.Fatalf("type %q", got.TypeKey)
	}
}

// A mounting that began before an opening balance may hold more than the
// activities show; the preview says so instead of stating a bare total.
func TestWorkshopMountImpactNamesUncertainUsage(t *testing.T) {
	x := newWorkshopSwapTest(t)
	x.commit(WorkshopChange{Kind: "opening", At: x.day(15), Target: workshopPartRef(x.first), Data: json.RawMessage(`{"balances":{"distance_m":900000}}`)})
	p := x.preview(x.mounting(x.first, x.day(10), workshopMountingInput{Start: x.day(10), GearID: x.bike, Slot: "chain", Until: x.day(16)}))
	if len(p.MountImpact.After.Effective) != 2 {
		t.Fatalf("after %+v", p.MountImpact.After.Effective)
	}
	for _, m := range p.MountImpact.After.Effective {
		want := workshop.CertaintyExact
		if m.PartID == x.first {
			want = workshop.CertaintyMinimum
		}
		if c := m.Totals[workshop.DistanceM]; c.Certainty != want || c.Value != m.DistanceM {
			t.Fatalf("%s: %+v", m.PartID, c)
		}
	}
}
