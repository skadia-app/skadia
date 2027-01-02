package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// mountTest seeds a workshop with the older helpers. The installations and
// the places run through the strict account checks.
type mountTest struct {
	workshopMergeTest
	strict *DB
	ctx    context.Context
	start  time.Time
	bike   string
}

func newMountTest(t *testing.T) mountTest {
	t.Helper()
	db, owner := gearTestDB(t)
	x := mountTest{workshopMergeTest{t, db, owner}, strictDB(t), dbaccount.As(t.Context(), owner), time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -40), ""}
	r := x.commit(
		WorkshopChange{Kind: "takeover", At: x.start, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
		WorkshopChange{Kind: "create", At: x.start, Order: 1, Target: WorkshopRef{Kind: "gear", LocalRef: "bike"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.road","templateKey":"bike","name":"Road bike"}}`)},
		WorkshopChange{Kind: "status", At: x.start, Order: 2, Target: WorkshopRef{Kind: "gear", LocalRef: "bike"}, Data: json.RawMessage(`{"state":"active"}`)},
	)
	x.bike = r.References["bike"].ID
	return x
}

func (x mountTest) day(n int) string { return x.start.AddDate(0, 0, n).Format(time.DateOnly) }

// part creates a part on a day, with further identity fields.
func (x mountTest) part(n int, typeKey, name, more string) string {
	x.t.Helper()
	r := x.commit(WorkshopChange{Kind: "create", At: x.start.AddDate(0, 0, n).Add(9 * time.Hour), Target: WorkshopRef{Kind: "part", LocalRef: "new"},
		Data: fmt.Appendf(nil, `{"identity":{"typeKey":%q,"name":%q%s}}`, typeKey, name, more)})
	return r.References["new"].ID
}

func (x mountTest) move(at time.Time, data string) {
	x.t.Helper()
	var e workshop.Effects
	if err := json.Unmarshal([]byte(data), &e); err != nil {
		x.t.Fatal(err)
	}
	x.commit(WorkshopChange{Kind: "move", At: at, Target: WorkshopRef{Kind: "part", ID: e.Moves[len(e.Moves)-1].PartID}, Data: json.RawMessage(data)})
}

// ride counts for whatever is mounted at noon.
func (x mountTest) ride(n int) {
	id := uuid.NewString()
	x.run(`INSERT INTO activities(id,user_id,sport_type,started_at,distance_m,moving_time_s,is_group_secondary) VALUES($1,$2,'cycling',$3,30000,3600,false)`, id, x.owner, x.start.AddDate(0, 0, n).Add(12*time.Hour))
	x.run(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'primary','user')`, x.owner, id, x.bike)
}

// install plans the placements and records them only with save.
func (x mountTest) install(save bool, placements ...WorkshopPlacement) (WorkshopDecision, []string, error) {
	x.t.Helper()
	tx, err := x.strict.workshopTx(x.ctx, x.owner, pgx.TxOptions{})
	if err != nil {
		x.t.Fatal(err)
	}
	defer tx.Rollback(x.ctx)
	var decision WorkshopDecision
	review := WorkshopReview{Submitted: time.Now(), Allow: func(d WorkshopDecision) (bool, error) { decision = d; return save, nil }}
	w, err := x.strict.ReviewWorkshopTx(x.ctx, tx, x.owner, review)
	if err != nil {
		x.t.Fatal(err)
	}
	installed, err := w.MountParts(x.ctx, placements)
	if err != nil {
		return decision, installed, err
	}
	return decision, installed, tx.Commit(x.ctx)
}

func (x mountTest) installed(placements ...WorkshopPlacement) (WorkshopDecision, []string) {
	x.t.Helper()
	d, r, err := x.install(true, placements...)
	if err != nil {
		x.t.Fatalf("install: %v", err)
	}
	return d, r
}

func (x mountTest) refused(reason WorkshopMountReason, placements ...WorkshopPlacement) WorkshopMountError {
	x.t.Helper()
	rev := x.revision()
	_, _, err := x.install(true, placements...)
	e, ok := errors.AsType[*WorkshopMountError](err)
	if !ok || e.Reason != reason {
		x.t.Fatalf("want %q, got %v", reason, err)
	}
	if x.revision() != rev {
		x.t.Fatal("a refused installation changed the workshop")
	}
	return *e
}

func (x mountTest) onBike(part, slot string, n int) WorkshopPlacement {
	return WorkshopPlacement{Part: part, Holder: workshopGear(x.bike), Slot: slot, Day: x.day(n)}
}

func (x mountTest) projection() workshop.Projection {
	x.t.Helper()
	s, err := loadWorkshopSnapshot(x.t.Context(), x.db.Pool, x.owner)
	if err != nil {
		x.t.Fatal(err)
	}
	return s.projection
}

func TestWorkshopMountSwapsChain(t *testing.T) {
	x := newMountTest(t)
	old, next := x.part(0, "bike.chain", "Worn chain", ""), x.part(30, "bike.chain", "Fresh chain", "")
	x.move(x.start.AddDate(0, 0, 1), fmt.Sprintf(`{"moves":[{"partId":%q,"gearId":%q,"slot":"chain"}]}`, old, x.bike))
	x.commit(WorkshopChange{Kind: "service", At: x.start.AddDate(0, 0, 2), Target: WorkshopRef{Kind: "part", ID: old},
		Data: fmt.Appendf(nil, `{"service":{"task":{"name":"Wax","start":%q,"zone":"UTC","conditions":[{"metric":"distance_m","limit":300000}]}}}`, x.start.AddDate(0, 0, 2).Format(time.RFC3339))})
	for _, n := range []int{5, 10, 25, 30} {
		x.ride(n)
	}
	swap := x.onBike(next, "", 20)
	x.refused(WorkshopMountOccupied, swap)
	swap.Replaces = []WorkshopReplacement{{old, workshop.StatusRetired}}
	d, _ := x.installed(swap)
	if d.Direct || len(d.Removals) != 1 || d.Removals[0].Activities != 2 || d.Removals[0].DistanceM != 60000 || d.Removals[0].State != workshop.StatusRetired ||
		!d.Removals[0].Until.Equal(x.start.AddDate(0, 0, 20)) || len(d.Installations) != 1 || len(d.Installations[0].Intervals) != 1 {
		t.Fatalf("decision %+v", d)
	}
	if i := d.Installations[0].Intervals[0]; i.Name != "Wax" || len(i.Conditions) != 1 || i.Conditions[0].Limit != 300000 || len(d.Uses) != 0 {
		t.Fatalf("interval %+v, uses %+v", i, d.Uses)
	}
	p := x.projection()
	if span, ok := p.PartMount(next); !ok || span.Slot != "chain" || !span.Start.Equal(x.start.AddDate(0, 0, 20)) {
		t.Fatalf("new chain %+v", span)
	}
	if p.Lifecycle.At(workshopPart(old), time.Now()).State != workshop.StatusRetired {
		t.Fatal("the old chain is not retired")
	}
	task := p.Services.Tasks[slices.IndexFunc(p.Services.Tasks, func(t workshop.ServiceTask) bool { return t.Target.ID == next })]
	if task.Name != "Wax" || !task.Start.Equal(x.start.AddDate(0, 0, 20)) {
		t.Fatalf("interval %+v", task)
	}
	// The same installation again changes nothing, whatever became of the old part.
	rev := x.revision()
	if d, r := x.installed(swap); !d.Direct || len(d.Changes) != 0 || len(r) != 0 || x.revision() != rev {
		t.Fatalf("repeated %+v %+v", d, r)
	}
}

func TestWorkshopMountDirectness(t *testing.T) {
	x := newMountTest(t)
	first, second := x.part(30, "bike.chain", "First", ""), x.part(30, "bike.cassette", "Second", "")
	if d, _, _ := x.install(false, x.onBike(first, "", 10), x.onBike(second, "", 10)); d.Direct || len(d.Installations) != 2 {
		t.Fatalf("two parts %+v", d)
	}
	if d, _ := x.installed(x.onBike(first, "", 10)); !d.Direct {
		t.Fatalf("a new part at a free place %+v", d)
	}
	// One of two is there already. The request still has several parts.
	both := []WorkshopPlacement{x.onBike(first, "", 10), x.onBike(second, "", 10)}
	if d, _, _ := x.install(false, both...); d.Direct || len(d.Installations) != 1 {
		t.Fatalf("partly repeated %+v", d)
	}
	if _, parts := x.installed(both...); !slices.Equal(parts, []string{second}) {
		t.Fatalf("installed %v", parts)
	}
	if _, parts := x.installed(both...); len(parts) != 0 {
		t.Fatalf("repeated %v", parts)
	}
	// Used, but from today on.
	x.move(x.start.AddDate(0, 0, 12), fmt.Sprintf(`{"moves":[{"partId":%q}]}`, first))
	if d, _, _ := x.install(false, x.onBike(first, "", 20)); d.Direct {
		t.Fatal("used part in the past")
	}
	if d, _, _ := x.install(false, x.onBike(first, "", 40)); !d.Direct {
		t.Fatal("used part from today")
	}
}

// newVagueWheel takes over a bike whose wheel has no recorded side, and
// stores another wheel.
func newVagueWheel(t *testing.T) (x mountTest, old, wheel string) {
	t.Helper()
	db, owner := gearTestDB(t)
	x = mountTest{workshopMergeTest{t, db, owner}, strictDB(t), dbaccount.As(t.Context(), owner), time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -40), uuid.NewString()}
	old = uuid.NewString()
	x.run(`INSERT INTO gear(id,user_id,name,type,scope) VALUES($1,$2,'Old bike','bike.road','bike')`, x.bike, owner)
	x.run(`INSERT INTO gear_components(id,user_id,gear_id,name,type,type_key,status,installed_at) VALUES($1,$2,$3,'Vague wheel','bike.wheel','bike.wheel','active',$4)`, old, owner, x.bike, x.start)
	x.commit(WorkshopChange{Kind: "takeover", At: x.start, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
	wheel = x.part(0, "bike.wheel", "New wheel", "")
	return x, old, wheel
}

// An older wheel without a recorded side may be the one at this place.
func TestWorkshopMountUnclearNeighbour(t *testing.T) {
	x, old, wheel := newVagueWheel(t)
	d, _, err := x.install(false, x.onBike(wheel, "wheel_front", 40))
	if !errors.Is(err, ErrWorkshopPreviewOnly) || d.Direct || len(d.Installations) != 1 || len(d.Installations[0].Other) != 1 || d.Installations[0].Other[0].ID != old {
		t.Fatalf("unclear neighbour %+v %v", d, err)
	}
	// Named as replaced it leaves its place, wherever that was.
	swap := x.onBike(wheel, "wheel_front", 40)
	swap.Replaces = []WorkshopReplacement{{old, workshop.StatusStored}}
	if d, _ := x.installed(swap); d.Direct || len(d.Removals) != 1 || !d.Removals[0].SinceUnknown || !d.Removals[0].AtLeast || len(d.Installations[0].Other) != 0 {
		t.Fatalf("replaced %+v", d)
	}
}

// A wheel brings its tire along, which an older tire without a position on
// the bike may meet. The approval also names where the tire counts.
func TestWorkshopMountBringsParts(t *testing.T) {
	x := newMountTest(t)
	wheel, tire, second := x.part(0, "bike.wheel", "Wheel", `,"templateKey":"bike.wheel"`), x.part(0, "bike.tire", "Tire", ""), x.part(0, "bike.tire", "Second tire", "")
	if d, _ := x.installed(WorkshopPlacement{Part: tire, Holder: workshopPart(wheel), Day: x.day(2)}); !d.Direct || len(d.Uses) != 0 {
		t.Fatalf("stored wheel %+v", d)
	}
	d, _ := x.installed(x.onBike(wheel, "wheel_front", 4))
	if !d.Direct || len(d.Uses) != 1 || d.Uses[0].Part != "Tire" || d.Uses[0].Gear != "Road bike" || d.Uses[0].Position != "tire_front" || !d.Uses[0].Since.Equal(x.start.AddDate(0, 0, 4)) {
		t.Fatalf("wheel with a tire %+v", d)
	}
	x.move(x.start.AddDate(0, 0, 20), fmt.Sprintf(`{"moves":[{"partId":%q}]}`, wheel))
	rear := x.part(0, "bike.wheel", "Rear wheel", `,"templateKey":"bike.wheel"`)
	x.move(x.start.AddDate(0, 0, 3), fmt.Sprintf(`{"moves":[{"partId":%q,"gearId":%q,"slot":"wheel_rear"}]}`, rear, x.bike))
	x.move(x.start.AddDate(0, 0, 9), fmt.Sprintf(`{"moves":[{"partId":%q}]}`, rear))
	// The wheel has left the bike since: nothing is removed, but the past use counts.
	d, _, err := x.install(false, WorkshopPlacement{Part: second, Holder: workshopPart(rear), Day: x.day(5)})
	if !errors.Is(err, ErrWorkshopPreviewOnly) || d.Direct || len(d.Removals) != 0 || len(d.Uses) != 1 || !d.Uses[0].Until.Equal(x.start.AddDate(0, 0, 9)) {
		t.Fatalf("past use %+v %v", d, err)
	}
}

// The wheel is in storage when its tire is replaced. What the tire did on the
// bike before still belongs to the approval.
func TestWorkshopMountCountsUsageOfStoredAssembly(t *testing.T) {
	x := newMountTest(t)
	wheel, old, next := x.part(0, "bike.wheel", "Wheel", `,"templateKey":"bike.wheel"`), x.part(0, "bike.tire", "Old tire", ""), x.part(0, "bike.tire", "New tire", "")
	x.move(x.start.AddDate(0, 0, 1), fmt.Sprintf(`{"moves":[{"partId":%[1]q,"gearId":%[2]q,"slot":"wheel_front"},{"partId":%[3]q,"parentId":%[1]q,"slot":"tire"}]}`, wheel, x.bike, old))
	x.ride(5)
	x.move(x.start.AddDate(0, 0, 9), fmt.Sprintf(`{"moves":[{"partId":%q}]}`, wheel))
	x.ride(10)
	d, _ := x.installed(WorkshopPlacement{Part: next, Holder: workshopPart(wheel), Day: x.day(11), Replaces: []WorkshopReplacement{{old, workshop.StatusStored}}})
	if len(d.Removals) != 1 || d.Removals[0].Parent != "Wheel" || d.Removals[0].Activities != 1 || d.Removals[0].DistanceM != 30000 {
		t.Fatalf("%+v", d.Removals)
	}
}

func TestWorkshopMountUnclearNeighbourOfBroughtPart(t *testing.T) {
	x, old, wheel := newVagueWheel(t)
	vague := x.part(0, "bike.tire", "Vague tire", "")
	x.move(x.start.AddDate(0, 0, 1), fmt.Sprintf(`{"moves":[{"partId":%q,"gearId":%q}]}`, vague, x.bike))
	x.move(x.start.AddDate(0, 0, 2), fmt.Sprintf(`{"moves":[{"partId":%q}]}`, old))
	x.installed(WorkshopPlacement{Part: x.part(0, "bike.tire", "New tire", ""), Holder: workshopPart(wheel), Day: x.day(3)})
	d, _, err := x.install(false, x.onBike(wheel, "wheel_front", 5))
	if !errors.Is(err, ErrWorkshopPreviewOnly) || d.Direct || len(d.Installations[0].Other) != 1 || d.Installations[0].Other[0].ID != vague {
		t.Fatalf("neighbour of the tire %+v %v", d, err)
	}
}

// A part without a position may be at any place that takes it.
func TestPlaceRivalsWithoutPosition(t *testing.T) {
	x, old, wheel := newVagueWheel(t)
	x.move(x.start.AddDate(0, 0, 2), fmt.Sprintf(`{"moves":[{"partId":%q}]}`, old))
	inside, belt := x.part(0, "bike.tire", "Tire", ""), x.part(0, "bike.belt", "Belt", "")
	x.move(x.start.AddDate(0, 0, 3), fmt.Sprintf(`{"moves":[{"partId":%[1]q,"gearId":%[2]q,"slot":"wheel_front"},{"partId":%[3]q,"parentId":%[1]q,"slot":"tire"}]}`, wheel, x.bike, inside))
	x.move(x.start.AddDate(0, 0, 3), fmt.Sprintf(`{"moves":[{"partId":%q,"gearId":%q,"slot":"belt"}]}`, belt, x.bike))
	s, err := loadWorkshopSnapshot(t.Context(), x.db.Pool, x.owner)
	if err != nil {
		t.Fatal(err)
	}
	r := s.projection.WithRecordedTypes(s.catalog).WorkshopCatalog()
	for typeKey, want := range map[string]string{"bike.tire": inside, "bike.chain": belt} {
		part := x.part(0, typeKey, "New", "")
		if s, err = loadWorkshopSnapshot(t.Context(), x.db.Pool, x.owner); err != nil {
			t.Fatal(err)
		}
		got := placeRivals(r, s.projection, workshop.DirectSpan{PartID: part, GearID: x.bike, Start: x.start.AddDate(0, 0, 5)})
		if !slices.Contains(got, want) {
			t.Errorf("%s: %v", typeKey, got)
		}
	}
}

func TestWorkshopMountOpenSideNeedsEditor(t *testing.T) {
	m := WorkshopPlacement{Slot: workshop.BikeRight, Side: "right"}
	p, err := m.choosePlace([]workshop.MountPlace{{Slot: m.Slot, Editor: true}})
	if err != nil || !p.Editor {
		t.Fatalf("open side: %+v %v", p, err)
	}
	if _, err := m.choosePlace([]workshop.MountPlace{{Slot: m.Slot, Side: "left"}}); err == nil {
		t.Fatal("accepted the wrong side")
	}
}

func TestWorkshopMountRefuses(t *testing.T) {
	x := newMountTest(t)
	chain, other := x.part(0, "bike.chain", "Chain", ""), x.part(0, "bike.chain", "Other", `,"purchasedAt":"`+x.day(5)+`"`)
	x.refused(WorkshopMountPurchase, x.onBike(other, "chain", 4))
	x.refused(WorkshopMountFuture, x.onBike(chain, "chain", 42))
	x.refused(WorkshopMountTwice, x.onBike(chain, "chain", 10), x.onBike(chain, "chain", 11))
	x.refused(WorkshopMountTwice, x.onBike(chain, "chain", 10), x.onBike(other, "chain", 10))
	x.refused(WorkshopMountNoPlace, x.onBike(chain, "cassette", 10))
	tire := x.part(0, "bike.tire", "Tire", "")
	if e := x.refused(WorkshopMountPlaces, x.onBike(x.part(0, "bike.wheel", "Wheel", `,"templateKey":"bike.wheel"`), "", 10)); !slices.Equal(e.Slots, []string{"wheel_front", "wheel_rear"}) {
		t.Fatal(e.Slots)
	}
	wrong := x.onBike(chain, "chain", 10)
	wrong.Replaces = []WorkshopReplacement{{tire, workshop.StatusStored}}
	x.refused(WorkshopMountNotThere, wrong)
	wrong.Replaces, wrong.Fill = nil, workshop.KeepFill
	x.refused(WorkshopMountNoFill, wrong)

	// Free on the day, taken in between.
	x.move(x.start.AddDate(0, 0, 15), fmt.Sprintf(`{"moves":[{"partId":%q,"gearId":%q,"slot":"chain"}]}`, other, x.bike))
	gap := x.onBike(chain, "chain", 10)
	gap.Replaces = []WorkshopReplacement{{other, workshop.StatusStored}}
	x.refused(WorkshopMountGap, gap)
	x.move(x.start.AddDate(0, 0, 20), fmt.Sprintf(`{"moves":[{"partId":%q}]}`, other))
	x.refused(WorkshopMountGap, x.onBike(chain, "chain", 10))
	// The part itself has a later entry.
	x.refused(WorkshopMountLater, x.onBike(other, "chain", 12))
	// It is somewhere else already.
	x.installed(x.onBike(chain, "chain", 25))
	x.refused(WorkshopMountNotStored, x.onBike(chain, "chain", 24))
	// Another account sees none of it.
	_, stranger := gearTestDB(t)
	x.owner, x.ctx = stranger, dbaccount.As(t.Context(), stranger)
	x.commit(WorkshopChange{Kind: "takeover", At: x.start, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
	if _, _, err := x.install(true, x.onBike(tire, "", 30)); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatal(err)
	}
}

func TestWorkshopMountAllOrNothing(t *testing.T) {
	x := newMountTest(t)
	chain, cassette := x.part(0, "bike.chain", "Chain", ""), x.part(0, "bike.cassette", "Cassette", "")
	e := x.refused(WorkshopMountNoPlace, x.onBike(chain, "chain", 10), x.onBike(cassette, "chain", 10))
	if e.Index != 1 {
		t.Fatal(e.Index)
	}
	x.installed(x.onBike(cassette, "", 12), x.onBike(chain, "chain", 10))
	p := x.projection()
	for _, id := range []string{chain, cassette} {
		if _, ok := p.PartMount(id); !ok {
			t.Fatal("missing part")
		}
	}
}

func TestWorkshopMountOpensFill(t *testing.T) {
	x := newMountTest(t)
	wheel, old, next := x.part(0, "bike.wheel", "Wheel", `,"templateKey":"bike.wheel"`), x.part(0, "bike.tire", "Old tire", ""), x.part(0, "bike.tire", "New tire", "")
	fill := x.commit(
		WorkshopChange{Kind: "create", At: x.start.AddDate(0, 0, 1), Target: WorkshopRef{Kind: "part", LocalRef: "fill"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.tubeless_sealant","name":"Sealant"}}`)},
		WorkshopChange{Kind: "move", At: x.start.AddDate(0, 0, 1), Order: 1, Target: WorkshopRef{Kind: "part", ID: wheel}, Data: fmt.Appendf(nil,
			`{"moves":[{"partId":%[1]q,"gearId":%[2]q,"slot":"wheel_front"},{"partId":%[3]q,"parentId":%[1]q,"slot":"tire"},{"partId":"fill","parentId":%[1]q,"slot":"sealant"}],"actions":[{"partId":"fill","parentId":%[1]q,"kind":"initialFill","volume":80,"unit":"ml","confirmedClosed":true}]}`, wheel, x.bike, old)},
	).References["fill"].ID
	swap := WorkshopPlacement{Part: next, Holder: workshopPart(wheel), Day: x.day(10), Replaces: []WorkshopReplacement{{old, workshop.StatusStored}}}
	x.refused(WorkshopMountFillChoice, swap)
	for _, choice := range []string{workshop.KeepFill, workshop.DiscardFill} {
		swap.Fill = choice
		d, _, err := x.install(choice == workshop.DiscardFill, swap)
		if (err != nil) == (choice == workshop.DiscardFill) || len(d.Installations) != 1 || !slices.Equal(d.Installations[0].Fills, []WorkshopFillChoice{{choice, "Sealant"}}) {
			t.Fatalf("%s: %+v %v", choice, d, err)
		}
	}
	if _, mounted := x.projection().PartMount(fill); mounted {
		t.Fatal("discarded sealant is still there")
	}
}

// The new tire goes on the bike itself, the old one leaves its wheel open.
func TestWorkshopMountOpensFillElsewhere(t *testing.T) {
	x := newMountTest(t)
	wheel, old, next := x.part(0, "bike.wheel", "Wheel", `,"templateKey":"bike.wheel"`), x.part(0, "bike.tire", "Old tire", ""), x.part(0, "bike.tire", "New tire", "")
	x.commit(
		WorkshopChange{Kind: "create", At: x.start.AddDate(0, 0, 1), Target: WorkshopRef{Kind: "part", LocalRef: "fill"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.tubeless_sealant","name":"Sealant"}}`)},
		WorkshopChange{Kind: "move", At: x.start.AddDate(0, 0, 1), Order: 1, Target: WorkshopRef{Kind: "part", ID: wheel}, Data: fmt.Appendf(nil,
			`{"moves":[{"partId":%[1]q,"gearId":%[2]q,"slot":"wheel_front"},{"partId":%[3]q,"parentId":%[1]q,"slot":"tire"},{"partId":"fill","parentId":%[1]q,"slot":"sealant"}],"actions":[{"partId":"fill","parentId":%[1]q,"kind":"initialFill","volume":80,"unit":"ml","confirmedClosed":true}]}`, wheel, x.bike, old)},
	)
	swap := x.onBike(next, "tire_front", 10)
	swap.Replaces = []WorkshopReplacement{{old, workshop.StatusStored}}
	x.refused(WorkshopMountFillChoice, swap)
	swap.Fill = workshop.DiscardFill
	if d, _ := x.installed(swap); len(d.Installations) != 1 || len(d.Installations[0].Fills) != 1 {
		t.Fatalf("%+v", d)
	}
}

func TestWorkshopMountAfterLastEntryOfDay(t *testing.T) {
	x := newMountTest(t)
	chain, other := x.part(0, "bike.chain", "Chain", ""), x.part(0, "bike.chain", "Other", "")
	x.move(x.start.AddDate(0, 0, 5), fmt.Sprintf(`{"moves":[{"partId":%q,"gearId":%q,"slot":"chain"}]}`, other, x.bike))
	x.move(x.start.AddDate(0, 0, 11).Add(-time.Microsecond), fmt.Sprintf(`{"moves":[{"partId":%q}]}`, other))
	x.refused(WorkshopMountPreview, x.onBike(chain, "chain", 10))
	x.installed(x.onBike(chain, "chain", 11))
}

// One part takes the place of several whose interval is not the same.
func TestWorkshopMountMergesIntervals(t *testing.T) {
	x := newMountTest(t)
	var old []WorkshopReplacement
	for i := range 2 {
		id := x.part(0, "bike.handlebar_remote", fmt.Sprint("Remote ", i), "")
		x.move(x.start.AddDate(0, 0, 1), fmt.Sprintf(`{"moves":[{"partId":%q,"gearId":%q,"slot":%q}]}`, id, x.bike, workshop.BikeRemoteLeft))
		x.commit(WorkshopChange{Kind: "service", At: x.start.AddDate(0, 0, 2), Target: WorkshopRef{Kind: "part", ID: id},
			Data: fmt.Appendf(nil, `{"service":{"task":{"key":"battery","name":"Battery","start":%q,"zone":"UTC","conditions":[{"metric":"distance_m","limit":%d}]}}}`, x.start.AddDate(0, 0, 2).Format(time.RFC3339), 300000*(i+1))})
		old = append(old, WorkshopReplacement{id, workshop.StatusStored})
	}
	swap := x.onBike(x.part(0, "bike.handlebar_remote", "New remote", ""), workshop.BikeRemoteLeft, 10)
	swap.Replaces = old
	x.refused(WorkshopMountIntervals, swap)
	swap.FreshIntervals = true
	if d, _ := x.installed(swap); len(d.Removals) != 2 || len(d.Installations[0].Intervals) != 0 {
		t.Fatalf("%+v", d)
	}
}

func TestWorkshopMountIntervalExamples(t *testing.T) {
	raw, err := os.ReadFile("../workshop/testdata/interval_transfer.json")
	if err != nil {
		t.Fatal(err)
	}
	var examples struct {
		Rules []struct {
			Name string
			A, B workshop.TaskDefinition
			Same bool
		}
	}
	if err := json.Unmarshal(raw, &examples); err != nil || len(examples.Rules) == 0 {
		t.Fatalf("examples: %v", err)
	}
	for _, x := range examples.Rules {
		x.A.Key, x.B.Key = "wax", "wax"
		got, err := mergedIntervals([]workshop.TaskDefinition{x.A, x.B})
		if x.Same {
			if err != nil || len(got) != 1 || !slices.Equal(got[0].Conditions, x.A.Conditions) {
				t.Errorf("%s: %+v %v", x.Name, got, err)
			}
		} else if e, ok := errors.AsType[*WorkshopMountError](err); !ok || e.Reason != WorkshopMountIntervals {
			t.Errorf("%s: %v", x.Name, err)
		}
	}
}
