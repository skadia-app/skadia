package workshop

import (
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

// The children of a legacy bike that received the bike layout get the one
// position their type has, or the side they record; parts the evidence
// cannot place, or that would share a position, stay open. Gear without
// an inferred layout keeps its children as they are.
func TestPlaceLegacyChildren(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	defs := map[Target]AssemblyDefinition{}
	add := func(kind, id, typeKey string, options map[string]string) {
		d := baseDefinition(r, Target{kind, id}, typeKey, "")
		d.Options = options
		defs[d.Target] = d
	}
	add(GearTarget, "bike", "bike.mtb", nil)
	add(GearTarget, "other", "bike.mtb", nil)
	for _, id := range []string{"w1", "w2"} {
		add(PartTarget, id, "bike.wheel", nil)
	}
	add(PartTarget, "tire", "bike.tire", nil)
	add(PartTarget, "front", "bike.front_tire", nil)
	add(PartTarget, "pads", "bike.brake_pads", map[string]string{"position.front_rear": "rear"})
	add(PartTarget, "brake1", "bike.brake", nil)
	add(PartTarget, "fork", "bike.fork", nil)
	for _, id := range []string{"c1", "c2", "c3", "c4"} {
		add(PartTarget, id, "bike.chain", nil)
	}
	layout := func(target Target, key string) {
		d := defs[target]
		tpl := r.Templates[key]
		d.Template = &tpl
		defs[target] = d
	}
	layout(Target{GearTarget, "bike"}, "bike")
	layout(Target{PartTarget, "w1"}, "bike.wheel")
	at := func(day int) time.Time { return time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC) }
	report := LegacyReport{
		Templates: []LegacyTemplate{{Target{GearTarget, "bike"}, "bike"}, {Target{PartTarget, "w1"}, "bike.wheel"}},
		Baseline: []Change{
			{ID: "a", At: at(1), Moves: []Move{
				{PartID: "c3", GearID: "bike"},
				{PartID: "fork", GearID: "other"},
			}},
			{ID: "b", At: at(2), Moves: []Move{{PartID: "c3"}}},
			{ID: "c", At: at(3), Moves: []Move{
				{PartID: "w1", GearID: "bike"}, {PartID: "w2", GearID: "bike"},
				{PartID: "tire", ParentID: "w1"}, {PartID: "front", GearID: "bike"},
				{PartID: "pads", GearID: "bike"}, {PartID: "brake1", GearID: "bike"},
				{PartID: "fork", GearID: "bike"},
				{PartID: "c1", GearID: "bike", Slot: "chain", Exclusive: true}, {PartID: "c2", GearID: "bike"},
				{PartID: "c4", GearID: "other"},
			}},
		},
	}
	if err := report.PlaceLegacyChildren(r, defs); err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, c := range report.Baseline {
		for _, m := range c.Moves {
			if m.GearID != "" || m.ParentID != "" {
				got[m.PartID] = append(got[m.PartID], m.Slot)
			}
		}
	}
	want := map[string][]string{
		// One position for the type, also inside a wheel with the layout.
		"tire": {"tire"}, "fork": {"", "fork"},
		// The side the part records.
		"front": {"tire_front"}, "pads": {"pads_rear"},
		// Front or rear without evidence stays open.
		"w1": {""}, "w2": {""}, "brake1": {""},
		// The chain position held by the rotation chain: the earlier chain
		// takes it, the one beside the rotation chain stays open.
		"c3": {"chain"}, "c1": {"chain"}, "c2": {""},
		// Gear without an inferred layout is left as it is.
		"c4": {""},
	}
	for id, slots := range want {
		if !slices.Equal(got[id], slots) {
			t.Errorf("%s: slots %q, want %q", id, got[id], slots)
		}
	}
	for _, c := range report.Baseline {
		for _, m := range c.Moves {
			if m.Slot != "" && !m.Exclusive {
				t.Errorf("%s placed in %q without an exclusive position", m.PartID, m.Slot)
			}
		}
	}
}
