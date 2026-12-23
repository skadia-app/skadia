package workshop

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

func TestWorkshopTemplateBoundsEarlierNestedMount(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	bike, wheel := r.Templates["bike"], r.Templates["bike.wheel"]
	defs := []AssemblyDefinition{
		{Target: Target{GearTarget, "root"}, TypeKey: "bike.road", Template: &bike},
		{Target: Target{PartTarget, "wheel"}, TypeKey: "bike.wheel", Template: &wheel},
		{Target: Target{PartTarget, "first"}, TypeKey: "bike.tire"},
		{Target: Target{PartTarget, "next"}, TypeKey: "bike.tire"},
	}
	for i := range defs {
		defs[i] = defs[i].resolve(r)
	}
	p := Projection{Legacy: &Takeover{}}
	for _, d := range defs {
		p.Legacy.Inventory = append(p.Legacy.Inventory, Identity{Definition: d})
	}
	var steps []AssemblyChange
	add := func(id string, at int64, m Move) {
		steps = append(steps, AssemblyChange{ID: id, At: time.Unix(at, 0), Moves: []Move{m}})
	}
	add("install", 1, Move{PartID: "wheel", GearID: "root", Slot: "wheel_front"})
	add("later", 3, Move{PartID: "next", GearID: "root", Slot: "tire_front"})
	add("earlier", 2, Move{PartID: "first", ParentID: "wheel", Slot: "tire"})
	if err := p.replayInventory(steps); err != nil || p.Assembly.Blocked() {
		t.Fatalf("%v %+v", err, p.Assembly.Issues)
	}
	for _, s := range p.Timeline.Effective {
		if s.PartID == "first" && s.Position == "tire_front" && s.End.Equal(time.Unix(3, 0)) {
			return
		}
	}
	t.Fatalf("unbounded projected position: %+v", p.Timeline)
}

func TestWorkshopFirstDeclarationCoversEarlierMounts(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	declare := func(kind, id, typeKey string) AssemblyDefinition {
		return AssemblyDefinition{Target: Target{kind, id}, TypeKey: typeKey}.resolve(r)
	}
	step := func(id string, at int64, m []Move, defs ...AssemblyDefinition) AssemblyChange {
		return AssemblyChange{ID: id, At: time.Unix(at, 0), Moves: m, Definitions: defs}
	}
	mount := []Move{{PartID: "part", GearID: "root"}}
	blocked := func(steps ...AssemblyChange) bool {
		t.Helper()
		var p Projection
		if err := p.replayInventory(steps); err != nil {
			t.Fatal(err)
		}
		return p.Assembly.Blocked()
	}
	bike, part := declare(GearTarget, "root", "bike.road"), declare(PartTarget, "part", "bike.crank_arms")
	if blocked(step("bike", 10, nil, bike), step("part", 11, nil, part), step("mount", 1, mount)) {
		t.Fatal("a mount before the declarations is blocked")
	}
	if !blocked(step("bike", 10, nil, bike), step("mount", 1, mount)) {
		t.Fatal("mounted a part that was never declared")
	}
	// A later edit does not reach back before its date.
	unfit := declare(PartTarget, "part", "watercraft.seat")
	if !blocked(step("bike", 10, nil, bike), step("part", 11, nil, unfit), step("edit", 12, nil, part), step("mount", 1, mount)) {
		t.Fatal("the edited type applied before its date")
	}
	// An edit dated before the declaration stays in force behind it.
	if blocked(step("bike", 10, nil, bike), step("part", 11, nil, unfit), step("edit", 1, nil, part), step("mount", 2, mount)) {
		t.Fatal("the declaration undid the earlier edit")
	}
	if !blocked(step("bike", 10, nil, bike), step("part", 11, nil, unfit), step("edit", 3, nil, part), step("mount", 2, mount)) {
		t.Fatal("the backdated type applied before its date")
	}
}
