package workshop

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// placesFixture describes mounts on a tubeless road bike. The layouts of the
// bike and its wheels are recorded only if the test asks for it.
func placesFixture(recorded bool, moves ...Move) (catalog.Registry, AssemblyChange) {
	r := gear.Schema.WorkshopCatalog()
	bike := AssemblyDefinition{Target: Target{GearTarget, "bike"}, TypeKey: "bike.road",
		Options: map[string]string{"bike.drivetrain_type": "chain_derailleur", "brake_type": "disc"}, Numbers: map[string]float64{"bike.speeds": 12}}
	wheel := AssemblyDefinition{TypeKey: "bike.wheel", Options: map[string]string{"bike.tire_setup": "tubeless", "brake_type": "disc", "bike.drivetrain_type": "chain_derailleur"}}
	if recorded {
		bike.Template, wheel.Template = new(r.Templates["bike"]), new(r.Templates["bike.wheel"])
	}
	defs := []AssemblyDefinition{bike}
	types := map[string]string{"wheel": "bike.wheel", "tyre": "bike.tire", "chain": "bike.chain", "belt": "bike.belt", "spoke": "bike.individual_spoke", "hub": "bike.hub", "bar": "bike.handlebar", "lever": "bike.shift_lever", "fronttyre": "bike.front_tire"}
	for _, m := range moves {
		kind, _, _ := strings.Cut(m.PartID, "-")
		d := AssemblyDefinition{TypeKey: types[kind]}
		if kind == "wheel" {
			d = wheel
		}
		d.Target, d.TypePath = Target{PartTarget, m.PartID}, catalog.Lineage(r.ComponentTypes, d.TypeKey)
		defs = append(defs, d)
	}
	return r, AssemblyChange{ID: "start", At: day(1), Definitions: defs, Moves: moves}
}

// placesOn replays the fixture.
func placesOn(t *testing.T, recorded bool, moves ...Move) (catalog.Registry, Projection) {
	t.Helper()
	r, start := placesFixture(recorded, moves...)
	p := Projection{Definitions: map[Target]AssemblyDefinition{}}
	h, err := replayAssemblies(r, r, []AssemblyChange{start}, p.Definitions, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	p.Timeline, p.Lifecycle = h.Timeline, h.Lifecycle
	return r, p
}

func newPart(typeKey string) AssemblyDefinition {
	return AssemblyDefinition{Target: Target{PartTarget, "new"}, TypeKey: typeKey}
}

func placeKeys(places []MountPlace) string {
	var keys []string
	for _, m := range places {
		keys = append(keys, m.Holder.ID+":"+m.Slot)
	}
	return strings.Join(keys, " ")
}

func TestMountPlacesOnBikeAndAssemblies(t *testing.T) {
	wheels := []Move{{PartID: "wheel-f", GearID: "bike", Slot: "wheel_front"}, {PartID: "wheel-r", GearID: "bike", Slot: "wheel_rear"}}
	for _, recorded := range []bool{true, false} {
		r, p := placesOn(t, recorded, wheels...)
		bike := Target{GearTarget, "bike"}
		for typeKey, want := range map[string]string{
			"bike.tire":             "bike:tire_front bike:tire_rear wheel-f:tire wheel-r:tire",
			"bike.chain":            "bike:chain",
			"bike.cassette":         "bike:drivetrain wheel-r:cassette", // the front position of the catalog omits it
			"bike.tube":             "",                                 // a tubeless wheel excludes it
			"bike.belt":             "",
			"bike.shock":            "bike:shock", // the frame design is unknown
			"bike.individual_spoke": "wheel-f:individual_spoke wheel-r:individual_spoke",
			"bike.hub":              "wheel-f:hub wheel-r:hub",
			"bike.bottom_bracket":   "bike:" + BikeBracket,
			"shoes.insole":          "",
			"missing":               "",
		} {
			if got := placeKeys(p.MountPlaces(r, bike, newPart(typeKey), day(2))); got != want {
				t.Errorf("recorded=%v %s: %q, want %q", recorded, typeKey, got, want)
			}
		}
		tyre := p.MountPlaces(r, bike, newPart("bike.tire"), day(2))
		if m := tyre[3]; m.Side != "rear" || m.GearSlot != "tire_rear" || m.GearID != "bike" || m.Several {
			t.Errorf("rear tyre %+v", m)
		}
		if !tyre[0].SamePlace(tyre[2]) || tyre[0].SamePlace(tyre[3]) || tyre[2].SamePlace(tyre[3]) {
			t.Error("positions of the wheels and the bike do not match")
		}
		if m := p.MountPlaces(r, bike, newPart("bike.individual_spoke"), day(2))[0]; m.Several != recorded {
			t.Errorf("recorded=%v: several=%v", recorded, m.Several)
		}
		if m := p.MountPlaces(r, bike, newPart("bike.chain"), day(2))[0]; !slices.Equal(m.Unsure, []string{"unknownSpeed"}) {
			t.Errorf("unsure %v", m.Unsure)
		}
	}
}

func TestMountPlacesWithoutAssembly(t *testing.T) {
	r, p := placesOn(t, true)
	bike := Target{GearTarget, "bike"}
	if got := placeKeys(p.MountPlaces(r, bike, newPart("bike.hub"), day(2))); got != "bike:" {
		t.Fatal(got)
	}
	slow := newPart("bike.chain")
	slow.Numbers = map[string]float64{"bike.speeds": 11}
	if got := placeKeys(p.MountPlaces(r, bike, slow, day(2))); got != "" {
		t.Fatalf("chain for another cassette fits %q", got)
	}
	r, p = placesOn(t, true, Move{PartID: "bar", GearID: "bike", Slot: "handlebar"})
	if got := p.MountPlaces(r, bike, newPart("bike.shift_lever"), day(2)); len(got) != 4 || got[0].Side != "left" || got[3].Side != "right" {
		t.Fatalf("levers %+v", got)
	}
}

func TestPlaceOccupants(t *testing.T) {
	front := Move{PartID: "wheel-f", GearID: "bike", Slot: "wheel_front"}
	for _, tc := range []struct {
		name, typeKey, place, want string
		recorded                   bool
		moves                      []Move
	}{
		{"same position", "bike.chain", "bike:chain", "chain-a", true, []Move{{PartID: "chain-a", GearID: "bike", Slot: "chain"}}},
		{"excluding position", "bike.chain", "bike:chain", "belt-a", false, []Move{{PartID: "belt-a", GearID: "bike", Slot: "belt"}}},
		{"excluding part without a position", "bike.chain", "bike:chain", "belt-a?", false, []Move{{PartID: "belt-a", GearID: "bike"}}},
		{"tyre in the wheel", "bike.tire", "bike:tire_front", "tyre-a", true, []Move{front, {PartID: "tyre-a", ParentID: "wheel-f", Slot: "tire"}}},
		{"tyre on the bike", "bike.tire", "wheel-f:tire", "tyre-a", false, []Move{front, {PartID: "tyre-a", GearID: "bike", Slot: "tire_front"}}},
		{"other wheel", "bike.tire", "bike:tire_rear", "", true, []Move{front, {PartID: "tyre-a", ParentID: "wheel-f", Slot: "tire"}}},
		{"no position on the bike", "bike.tire", "wheel-f:tire", "tyre-a?", false, []Move{front, {PartID: "tyre-a", GearID: "bike"}}},
		{"no position in the wheel", "bike.tire", "bike:tire_front", "tyre-a?", false, []Move{front, {PartID: "tyre-a", ParentID: "wheel-f"}}},
		{"no position in the other wheel", "bike.tire", "bike:tire_rear", "", false, []Move{front, {PartID: "tyre-a", ParentID: "wheel-f"}}},
		{"general tyre for a front tyre", "bike.front_tire", "wheel-f:tire", "tyre-a?", false, []Move{front, {PartID: "tyre-a", GearID: "bike"}}},
		{"front tyre at the front", "bike.tire", "bike:tire_front", "fronttyre-a?", false, []Move{{PartID: "fronttyre-a", GearID: "bike"}}},
		{"front tyre at the rear", "bike.tire", "bike:tire_rear", "", false, []Move{{PartID: "fronttyre-a", GearID: "bike"}}},
		{"unrelated part", "bike.chain", "bike:chain", "", false, []Move{{PartID: "hub-a", GearID: "bike"}}},
		{"room for several", "bike.individual_spoke", "wheel-f:individual_spoke", "spoke-a", true, []Move{front, {PartID: "spoke-a", ParentID: "wheel-f", Slot: "individual_spoke"}}},
		{"lever on the bar", "bike.shift_lever", "bike:" + BikeLeft, "lever-a", true, []Move{{PartID: "bar", GearID: "bike", Slot: "handlebar"}, {PartID: "lever-a", ParentID: "bar", Slot: BikeLeft, BikePosition: BikeLeft, PositionReason: "mount"}}},
		{"lever on the other side", "bike.shift_lever", "bike:" + BikeRight, "", true, []Move{{PartID: "bar", GearID: "bike", Slot: "handlebar"}, {PartID: "lever-a", ParentID: "bar", Slot: BikeLeft, BikePosition: BikeLeft, PositionReason: "mount"}}},
		{"lever without a side", "bike.shift_lever", "bike:" + BikeLeft, "lever-a?", false, []Move{{PartID: "lever-a", GearID: "bike"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, p := placesOn(t, tc.recorded, tc.moves...)
			part := newPart(tc.typeKey)
			places := p.MountPlaces(r, Target{GearTarget, "bike"}, part, day(2))
			i := slices.IndexFunc(places, func(m MountPlace) bool { return m.Holder.ID+":"+m.Slot == tc.place })
			if i < 0 {
				t.Fatalf("places %s", placeKeys(places))
			}
			var got []string
			for _, o := range p.PlaceOccupants(r, places[i], part, day(2)) {
				id := o.PartID
				if o.Unclear {
					id += "?"
				}
				got = append(got, id)
			}
			if strings.Join(got, " ") != tc.want {
				t.Fatalf("occupants %q", got)
			}
		})
	}
}

func TestPlaceOccupantsOfUnknownPlace(t *testing.T) {
	r, p := placesOn(t, false)
	old := Target{PartTarget, "old"}
	p.Definitions[old] = AssemblyDefinition{Target: old, TypeKey: "bike.chain"}
	var err error
	if p.Lifecycle, err = BuildLifecycle(p.Timeline, []StatusChange{{Target: old, At: day(1), State: StatusUnknown, GearID: "bike"}}); err != nil {
		t.Fatal(err)
	}
	place := p.MountPlaces(r, Target{GearTarget, "bike"}, newPart("bike.chain"), day(2))[0]
	if got := p.PlaceOccupants(r, place, newPart("bike.chain"), day(2)); len(got) != 1 || got[0].PartID != "old" || !got[0].Unclear {
		t.Fatalf("occupants %+v", got)
	}
}

func TestPlaceOccupantsAfterDay(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	p := Projection{Definitions: map[Target]AssemblyDefinition{}}
	h, err := replayAssemblies(r, r, []AssemblyChange{
		{ID: "start", At: day(5), Definitions: []AssemblyDefinition{{Target: Target{GearTarget, "bike"}, TypeKey: "bike.road"}, {Target: Target{PartTarget, "old"}, TypeKey: "bike.chain"}}, Moves: []Move{{PartID: "old", GearID: "bike", Slot: "chain"}}},
		{ID: "end", At: day(8), Moves: []Move{{PartID: "old"}}},
	}, p.Definitions, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	p.Timeline, p.Lifecycle = h.Timeline, h.Lifecycle
	part := newPart("bike.chain")
	place := p.MountPlaces(r, Target{GearTarget, "bike"}, part, day(9))[0]
	for from, want := range map[int]int{2: 1, 6: 1, 8: 0} {
		if got := p.PlaceOccupants(r, place, part, day(from)); len(got) != want {
			t.Errorf("from day %d: %+v", from, got)
		}
	}
}

func TestAffectedFills(t *testing.T) {
	r, start := wheelFixture()
	start.Definitions = append(start.Definitions, AssemblyDefinition{Target: Target{PartTarget, "tyre"}, TypeKey: "bike.tire"})
	start.Moves = append(start.Moves, Move{PartID: "tyre", ParentID: "front", Slot: "tire"})
	p := Projection{Definitions: map[Target]AssemblyDefinition{}}
	h, err := replayAssemblies(r, r, []AssemblyChange{start}, p.Definitions, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	p.Timeline, p.Lifecycle = h.Timeline, h.Lifecycle
	// Only the closing tyre of the same wheel holds the sealant.
	for part, want := range map[string]int{"tyre": 1, "tube": 0, "front": 0, "missing": 0} {
		got := p.AffectedFills(r, part, time.Unix(2, 0))
		if len(got) != want || want == 1 && got[0] != (AffectedFill{"fill", "front"}) {
			t.Errorf("%s: %v", part, got)
		}
	}
}

// A wheel that moves between bikes brings its tyre to the front place of one
// of them only for a time.
func TestPlaceOccupantsInMovedWheel(t *testing.T) {
	r, start := placesFixture(true, Move{PartID: "wheel-f", GearID: "bike", Slot: "wheel_front"}, Move{PartID: "tyre-a", ParentID: "wheel-f", Slot: "tire"})
	p := Projection{Definitions: map[Target]AssemblyDefinition{}}
	other := start.Definitions[0]
	other.Target.ID = "other"
	start.Definitions = append(start.Definitions, other)
	h, err := replayAssemblies(r, r, []AssemblyChange{
		start,
		{ID: "away", At: day(4), Moves: []Move{{PartID: "wheel-f", GearID: "other", Slot: "wheel_front"}}},
		{ID: "back", At: day(6), Moves: []Move{{PartID: "wheel-f", GearID: "bike", Slot: "wheel_front"}}},
	}, p.Definitions, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	p.Timeline, p.Lifecycle = h.Timeline, h.Lifecycle
	part := newPart("bike.tire")
	occupied := func(gear, slot string, from int) string {
		places := p.MountPlaces(r, Target{GearTarget, gear}, part, day(from))
		place := places[slices.IndexFunc(places, func(m MountPlace) bool { return m.Slot == slot })]
		var out []string
		for _, o := range p.PlaceOccupants(r, place, part, day(from)) {
			end := "-"
			if !o.End.IsZero() {
				end = o.End.Format("2")
			}
			out = append(out, o.PartID+" "+o.Start.Format("2")+".."+end)
		}
		return strings.Join(out, ", ")
	}
	on := func(n int) string { return day(n).Format("2") }
	for _, tc := range []struct {
		gear, slot string
		from       int
		want       string
	}{
		{"bike", "tire_front", 2, "tyre-a " + on(1) + ".." + on(4) + ", tyre-a " + on(6) + "..-"},
		{"bike", "tire_front", 5, "tyre-a " + on(6) + "..-"},
		{"bike", "tire_front", 7, "tyre-a " + on(6) + "..-"},
		{"other", "tire_front", 2, "tyre-a " + on(4) + ".." + on(6)},
		// In the wheel itself it never moved.
		{"bike", "tire", 2, "tyre-a " + on(1) + "..-"},
	} {
		if got := occupied(tc.gear, tc.slot, tc.from); got != tc.want {
			t.Errorf("%s %s from day %d: %q, want %q", tc.gear, tc.slot, tc.from, got, tc.want)
		}
	}
}

// A layout of the account names its positions freely, so the side of a lever
// or crank arm there has to be stated in the workshop.
func TestMountPlacesInPersonalLayout(t *testing.T) {
	r, start := placesFixture(true)
	layout := r.Templates["bike"]
	layout.Key = catalog.PersonalPrefix + "layout"
	layout.Slots = append(slices.Clone(layout.Slots),
		catalog.WorkshopSlot{Key: "clamp", ComponentType: "bike.shift_lever"},
		catalog.WorkshopSlot{Key: "button", ComponentType: "bike.handlebar_remote"},
		catalog.WorkshopSlot{Key: "cranks", ComponentType: "bike.crank_arms"})
	start.Definitions[0].Template = &layout
	p := Projection{Definitions: map[Target]AssemblyDefinition{}}
	h, err := replayAssemblies(r, r, []AssemblyChange{start}, p.Definitions, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	p.Timeline, p.Lifecycle = h.Timeline, h.Lifecycle
	for typeKey, want := range map[string]bool{"bike.shift_lever": true, "bike.handlebar_remote": true, "bike.crank_arms": false} {
		got := p.MountPlaces(r, Target{GearTarget, "bike"}, newPart(typeKey), day(2))
		if len(got) != 1 || got[0].Editor != want {
			t.Errorf("%s: %+v", typeKey, got)
		}
	}
}

func TestMountPlacesPersonalLeverWithoutStandardSlots(t *testing.T) {
	r, _ := placesFixture(true)
	for _, holder := range []AssemblyDefinition{newPart("bike.wheel"), newPart("bike.handlebar")} {
		layout := r.Templates["bike"]
		layout.Key = catalog.PersonalPrefix + "custom"
		layout.Slots = []catalog.WorkshopSlot{{Key: BikeRight, ComponentType: "bike.shift_lever"}}
		holder.Template = &layout
		holder.Target.ID = "holder"
		p := Projection{Definitions: map[Target]AssemblyDefinition{holder.Target: holder}}
		lever := newPart("bike.shift_lever")
		for _, side := range []string{BikeLeft, BikeRight} {
			if _, ok := BikePlace(r, holder, lever, BikeRight, side); !ok {
				t.Fatalf("%s: expected %s to fit", holder.TypeKey, side)
			}
		}
		places := p.MountPlaces(r, holder.Target, lever, day(2))
		if len(places) != 1 || !places[0].Editor || places[0].Slot != BikeRight || places[0].Side != "" {
			t.Errorf("%s: %+v", holder.TypeKey, places)
		}
	}
}
