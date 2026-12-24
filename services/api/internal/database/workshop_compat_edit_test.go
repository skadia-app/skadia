package database

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (f takeoverFixture) identity(t *testing.T, target workshop.Target) workshop.IdentityInput {
	t.Helper()
	s, err := loadWorkshopSnapshot(t.Context(), f.db.Pool, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	i := s.projection.Identities[target]
	if i == nil {
		t.Fatalf("no identity for %v", target)
	}
	return i.IdentityInput
}

func (f takeoverFixture) state(t *testing.T, target workshop.Target) string {
	t.Helper()
	s, err := loadWorkshopSnapshot(t.Context(), f.db.Pool, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	return s.projection.Lifecycle.At(target, time.Now()).State
}

func wantConflict(t *testing.T, reason string, err error) {
	t.Helper()
	if got, _ := WorkshopConflictReason(err); !IsWorkshopPreviewRequired(err) || got != reason {
		t.Fatalf("want conflict %q, got %v", reason, err)
	}
}

// Details changed through the older endpoints are part of the journal: the
// workshop plans with them, and a later change there keeps them.
func TestWorkshopCompatGearDetails(t *testing.T) {
	db := mapLayerTestDB(t)
	f := switchedCompatFixture(t, db)
	ctx := t.Context()
	target := workshopGear(f.gear)
	attrs := map[string]any{"bike.frame_size_cm": "56", "serial_number": "SN-1"}
	g, err := db.UpdateGear(ctx, f.gear, &model.GearUpdate{Name: new("Gravel"), Brand: new("Acme"), PurchasedAt: new("2024-01-02"),
		Notes: new("blue"), WeightG: new(9000), Attributes: attrs, Modifiers: map[string]any{"is_electric": true}})
	if err != nil {
		t.Fatalf("update gear: %v", err)
	}
	if g.Name != "Gravel" || g.PurchasedAt == nil || *g.PurchasedAt != "2024-01-02" || g.Attributes["serial_number"] != "SN-1" {
		t.Fatalf("updated gear: %+v", g)
	}
	i := f.identity(t, target)
	if i.Name != "Gravel" || i.Brand != "Acme" || i.PurchasedAt != "2024-01-02" || i.Notes != "blue" || i.WeightG == nil || *i.WeightG != 9000 ||
		i.SerialNumber != "SN-1" || i.Attributes["bike.frame_size_cm"] != "56" {
		t.Fatalf("journal identity: %+v", i)
	}
	// The complete object as read changes nothing.
	n := f.operations(t)
	predicates := g.ApplicableSportPredicates
	if _, err := db.UpdateGear(ctx, f.gear, &model.GearUpdate{Name: &g.Name, Type: &g.Type, Scope: &g.Scope, Brand: g.Brand, PurchasedAt: g.PurchasedAt,
		Notes: g.Notes, IsRetired: &g.IsRetired, Attributes: g.Attributes, Modifiers: g.Modifiers, ApplicableSportPredicates: &predicates,
		Components: &[]model.GearComponentInput{}}); err != nil || f.operations(t) != n {
		t.Fatalf("unchanged gear: %d entries more, %v", f.operations(t)-n, err)
	}
	if _, err := db.UpdateGear(ctx, f.gear, &model.GearUpdate{Name: new("Tour")}); err != nil {
		t.Fatal(err)
	}
	if i := f.identity(t, target); i.Name != "Tour" || i.Brand != "Acme" || i.SerialNumber != "SN-1" {
		t.Fatalf("second change: %+v", i)
	}
}

func TestWorkshopCompatGearRetirement(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	ctx := t.Context()
	f.gear = insertGearForUsageTest(t, db, f.owner, "Unused")
	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	update := func(u model.GearUpdate) (*model.Gear, error) { return db.UpdateGear(ctx, f.gear, &u) }
	today := time.Now().UTC().Format(time.DateOnly)
	_, err := update(model.GearUpdate{RetiredAt: new(today)})
	wantConflict(t, WorkshopConflictHistory, err)
	// The takeover found the gear in use after this day.
	_, err = update(model.GearUpdate{IsRetired: new(true), RetiredAt: new("2024-03-01")})
	wantConflict(t, WorkshopConflictHistory, err)
	wantConflict(t, WorkshopConflictHistory, db.RecordGearStatus(ctx, f.owner, f.gear, "retired", "2024-03-01"))
	g, err := update(model.GearUpdate{IsRetired: new(true), RetiredAt: new(today)})
	if err != nil || !g.IsRetired || g.RetiredAt == nil || *g.RetiredAt != today {
		t.Fatalf("retired gear: %+v %v", g, err)
	}
	g, err = update(model.GearUpdate{IsRetired: new(false)})
	if err != nil || g.IsRetired || g.Status != "active" {
		t.Fatalf("reactivated gear: %+v %v", g, err)
	}
	// A recorded retirement moves to another day.
	if g, err = db.CreateGear(ctx, f.owner, &model.GearCreate{Name: "Older", Type: "bike"}); err != nil {
		t.Fatal(err)
	}
	f.gear = g.ID
	f.exec(t, `UPDATE workshop_operations SET effective_at=effective_at-interval '40 days' WHERE user_id=$1 AND target_id=$2`, f.owner, g.ID)
	if g, err = update(model.GearUpdate{IsRetired: new(true)}); err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().AddDate(0, 0, -10).Format(time.DateOnly)
	if g, err = update(model.GearUpdate{IsRetired: &g.IsRetired, RetiredAt: &day}); err != nil || g.RetiredAt == nil || *g.RetiredAt != day {
		t.Fatalf("corrected retirement: %+v %v", g, err)
	}
}

func TestWorkshopCompatPartDetails(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	ctx := t.Context()
	price := 30.0
	c, err := db.CreateComponent(ctx, f.gear, &model.GearComponentCreate{Name: "Chain", Type: "chain", PurchasePrice: &price})
	if err != nil {
		t.Fatal(err)
	}
	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	target := workshopPart(c.ID)
	type fields = componentUpdateArgs
	update := func(u fields) (*model.GearComponent, error) {
		return db.UpdateComponent(ctx, c.ID, u.name, u.typ, u.brand, nil, u.notes, u.retired, u.price, u.purchased, u.serial, u.weight, nil)
	}
	got, err := update(fields{name: new("Race chain"), brand: new("Acme"), purchased: new("2024-01-02"), serial: new("C-7"), weight: new(250), price: &price})
	if err != nil || got.Name != "Race chain" || got.PurchaseDate == nil || *got.PurchaseDate != "2024-01-02" {
		t.Fatalf("update part: %+v %v", got, err)
	}
	i := f.identity(t, target)
	if i.Name != "Race chain" || i.Brand != "Acme" || i.PurchasedAt != "2024-01-02" || i.SerialNumber != "C-7" || i.WeightG == nil || *i.WeightG != 250 {
		t.Fatalf("journal identity: %+v", i)
	}
	n := f.operations(t)
	if _, err := update(fields{name: new("Race chain"), typ: new("chain"), retired: new(false), price: &price}); err != nil || f.operations(t) != n {
		t.Fatalf("unchanged part: %d entries more, %v", f.operations(t)-n, err)
	}
	_, err = update(fields{price: new(35.0)})
	wantConflict(t, WorkshopConflictCost, err)
	if got, err = update(fields{typ: new("bike.cassette")}); err != nil || got.TypeKey == nil || *got.TypeKey != "bike.cassette" {
		t.Fatalf("part type: %+v %v", got, err)
	}
	if got, err = update(fields{retired: new(true)}); err != nil || got.Status != "retired" || got.GearID != "" {
		t.Fatalf("retired part: %+v %v", got, err)
	}
	if got, err = update(fields{retired: new(false)}); err != nil || got.Status != "stored" {
		t.Fatalf("part back in storage: %+v %v", got, err)
	}
	if got, err := db.UpdateComponent(ctx, uuid.NewString(), new("x"), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil); got != nil || err != nil {
		t.Fatalf("unknown part: %+v %v", got, err)
	}
}

type componentUpdateArgs struct {
	name, typ, brand, notes, purchased, serial *string

	price   *float64
	weight  *int
	retired *bool
}

func TestWorkshopCompatComponentList(t *testing.T) {
	db := mapLayerTestDB(t)
	f := switchedCompatFixture(t, db)
	ctx := t.Context()
	g, err := db.UpdateGear(ctx, f.gear, &model.GearUpdate{Components: &[]model.GearComponentInput{
		{Name: "Front", Type: "bike.tire", SlotKey: new("front_tire")}, {Name: "Saddle", Type: "bike.saddle"}}})
	if err != nil || len(g.Components) != 2 {
		t.Fatalf("add parts: %+v %v", g, err)
	}
	proposal := uuid.NewString()
	f.exec(t, `INSERT INTO gear_components(id,user_id,gear_id,name,type,status,review_status) VALUES($1,$2,$3,'Found','bike.chain','stored','pending_review')`, proposal, f.owner, f.gear)
	var saddle, front string
	list := []model.GearComponentInput{}
	for _, c := range g.Components {
		if c.Name == "Saddle" {
			saddle = c.ID
			continue
		}
		front = c.ID
		list = append(list, model.GearComponentInput{ID: c.ID, Name: "Front tyre", Type: c.Type, TypeKey: c.TypeKey, SlotKey: c.SlotKey, ParentComponentID: c.ParentComponentID})
	}
	if g, err = db.UpdateGear(ctx, f.gear, &model.GearUpdate{Components: &list}); err != nil || len(g.Components) != 1 || g.Components[0].Name != "Front tyre" {
		t.Fatalf("changed list: %+v %v", g, err)
	}
	if got := f.state(t, workshopPart(saddle)); got != workshop.StatusRetired {
		t.Fatalf("part missing from the list is %q", got)
	}
	var left bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM gear_components WHERE id=$1)`, proposal).Scan(&left); err != nil || left {
		t.Fatalf("missing proposal kept: %v %v", left, err)
	}
	n := f.operations(t)
	if _, err := db.UpdateGear(ctx, f.gear, &model.GearUpdate{Components: &list}); err != nil || f.operations(t) != n {
		t.Fatalf("unchanged list: %d entries more, %v", f.operations(t)-n, err)
	}
	foreign := []model.GearComponentInput{list[0], {ID: uuid.NewString(), Name: "Other", Type: "bike.chain"}}
	if _, err := db.UpdateGear(ctx, f.gear, &model.GearUpdate{Components: &foreign}); err == nil {
		t.Fatal("a part that is not on the gear was accepted")
	}
	if got := f.state(t, workshopPart(front)); got != workshop.StatusMounted {
		t.Fatalf("listed part is %q", got)
	}
}

// A new type brings its own sports only in place of those of the old type.
// Sports the user chose stay, and gear without sports stays without.
func TestWorkshopTypeChangeKeepsOwnSports(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	ctx := t.Context()
	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	sports := func(list ...gearpkg.GearDefaultPredicate) *[]gearpkg.GearDefaultPredicate {
		list = append([]gearpkg.GearDefaultPredicate{}, list...)
		return &list
	}
	if _, err := db.commitWorkshopCompat(ctx, f.owner, []WorkshopChange{{Kind: "catalog", At: time.Now().UTC(), Target: WorkshopRef{Kind: "account"},
		Data: json.RawMessage(`{"catalog":{"gearTypes":[{"key":"personal.hike","labels":{"en":"Hike"},"parentKey":"shoes.hiking","scope":"shoes"}]}}`)}}); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		from         string
		stored, want *[]gearpkg.GearDefaultPredicate
	}{
		"type defaults":    {"shoes", nil, sports(gearpkg.GearDefaultPredicate{SportType: "running"})},
		"own type":         {"personal.hike", nil, sports(gearpkg.GearDefaultPredicate{SportType: "running"})},
		"own sports":       {"shoes", sports(gearpkg.GearDefaultPredicate{SportType: "hiking"}), sports(gearpkg.GearDefaultPredicate{SportType: "hiking"})},
		"no sports":        {"shoes", sports(), sports()},
		"type without any": {"other", nil, sports()},
	} {
		t.Run(name, func(t *testing.T) {
			update := func(id string) {
				t.Helper()
				if g, err := db.UpdateGear(ctx, id, &model.GearUpdate{Type: new("shoes.running")}); err != nil || g.Type != "shoes.running" || !reflect.DeepEqual(g.ApplicableSportPredicates, *c.want) {
					t.Fatalf("changed type: %v %+v, want sports %+v", err, g, *c.want)
				}
			}
			correct := func(id string) {
				t.Helper()
				at := time.Now().UTC()
				if _, err := db.commitWorkshopCompat(ctx, f.owner, []WorkshopChange{{Kind: "retype", At: at, Target: WorkshopRef{Kind: workshop.GearTarget, ID: id}, Data: json.RawMessage(`{"typeKey":"shoes.running"}`)}}); err != nil {
					t.Fatal(err)
				}
				if g, err := db.GetGear(ctx, id); err != nil || g.Type != "shoes.running" || !reflect.DeepEqual(g.ApplicableSportPredicates, *c.want) {
					t.Fatalf("corrected type: %v %+v, want sports %+v", err, g, *c.want)
				}
			}
			for _, change := range []func(string){update, correct} {
				g, err := db.CreateGear(ctx, f.owner, &model.GearCreate{Name: "Shoes", Type: c.from, ApplicableSportPredicates: c.stored})
				if err != nil {
					t.Fatal(err)
				}
				change(g.ID)
			}
		})
	}
}

// A correction treats each later edit on its own: sports the user cleared
// stay cleared, also when the gear had those of its type before.
func TestWorkshopTypeCorrectionKeepsClearedSports(t *testing.T) {
	db, owner := gearTestDB(t)
	x := workshopMergeTest{t, db, owner}
	at := time.Now().UTC().Truncate(time.Second).AddDate(0, 0, -10)
	created := x.commit(
		WorkshopChange{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
		WorkshopChange{Kind: "create", At: at, Order: 1, Target: WorkshopRef{Kind: "gear", LocalRef: "shoes"}, Data: json.RawMessage(`{"identity":{"typeKey":"shoes","name":"Shoes"}}`)},
	)
	shoes := WorkshopRef{Kind: "gear", ID: created.References["shoes"].ID}
	x.commit(WorkshopChange{Kind: "edit", At: at.AddDate(0, 0, 4), Target: shoes, Data: json.RawMessage(`{"identity":{"typeKey":"shoes","name":"Shoes","applicableSportPredicates":[]}}`)})
	x.commit(WorkshopChange{Kind: "retype", At: at.AddDate(0, 0, 2), Target: shoes, Data: json.RawMessage(`{"typeKey":"shoes.running"}`)})
	s, err := loadWorkshopSnapshot(t.Context(), db.Pool, owner)
	if err != nil {
		t.Fatal(err)
	}
	for day, want := range map[int]int{1: 3, 3: 1, 5: 0} {
		if i := s.projection.IdentityAt(workshopGear(shoes.ID), at.AddDate(0, 0, day)); i == nil || (i.TypeKey == "shoes.running") != (day > 2) || len(i.ApplicableSportPredicates) != want {
			t.Errorf("day %d: %+v, want %d sports", day, i, want)
		}
	}
}
