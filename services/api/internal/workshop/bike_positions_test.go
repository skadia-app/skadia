package workshop

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

func TestBikePositionsRespectAppliedLayouts(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	bike := baseDefinition(r, Target{GearTarget, "bike"}, "bike.road", "bike")
	bar := baseDefinition(r, Target{PartTarget, "bar"}, "bike.handlebar", "")
	frame := baseDefinition(r, Target{PartTarget, "frame"}, "bike.frame", "")
	pedal := baseDefinition(r, Target{PartTarget, "pedal"}, "bike.pedals", "")
	layout := r.Templates["bike"]
	old := bike
	old.Template = &layout
	if len(BikeSlots(r, bike)) != 6 || len(BikeSlots(r, old)) != 6 || len(BikeSlots(r, bar)) != 4 || len(BikeSlots(r, frame)) != 2 {
		t.Fatal("missing supplemental seats")
	}
	for _, key := range []string{"bike.shift_lever", "bike.trigger", "bike.shift_brake_lever", "personal.special"} {
		lever := baseDefinition(r, Target{PartTarget, "lever"}, key, "")
		if catalog.IsPersonal(key) {
			lever.TypePath = []string{key, "bike.trigger"}
			lever.Defaults = &catalog.PartDefaults{Scopes: []string{"bike"}}
		}
		for _, holder := range []AssemblyDefinition{bike, bar, old, frame, pedal} {
			for _, side := range []string{BikeLeft, BikeRight} {
				pos, ok := BikePlace(r, holder, lever, side, "")
				if allowed := holder.Target == bike.Target || holder.Target == bar.Target; ok != allowed || ok && pos != side {
					t.Errorf("%s on %s at %s: %v", key, holder.TypeKey, side, ok)
				}
			}
		}
	}
	custom := catalog.WorkshopTemplate{Key: "personal.layout", ComponentType: pedal.TypeKey, Slots: []catalog.WorkshopSlot{{Key: BikeRight, ComponentType: "bike.trigger", Multiple: true}}}
	r.Templates[custom.Key] = custom
	trigger := baseDefinition(r, Target{PartTarget, "trigger"}, "bike.trigger", "")
	if _, ok := BikePlace(r, pedal, trigger, BikeRight, BikeRight); ok {
		t.Fatal("unapplied template")
	}
	pedal.Template = &custom
	if len(BikeSlots(r, pedal)) != 0 {
		t.Fatal("custom template changed")
	}
	if _, ok := BikePlace(r, pedal, trigger, BikeRight, ""); ok {
		t.Fatal("inferred side from custom name")
	}
	if pos, ok := BikePlace(r, pedal, trigger, BikeRight, BikeLeft); !ok || pos != BikeLeft {
		t.Fatal("local name hid explicit side")
	}
}

func TestBikeClaimsOnCustomMultipleSlotAndInStorage(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	p := Projection{Definitions: map[Target]AssemblyDefinition{}}
	for _, id := range []string{"a", "b", "c"} {
		target := Target{PartTarget, id}
		p.Definitions[target] = baseDefinition(r, target, "bike.trigger", "")
	}
	first := time.Unix(1, 0).UTC()
	later := first.Add(time.Hour)
	p.Timeline.Direct = []DirectSpan{{PartID: "a", ParentID: "bar", Slot: "custom", BikePosition: BikeLeft, Start: first}, {PartID: "b", ParentID: "bar", Slot: "custom", BikePosition: BikeRight, Start: first}, {PartID: "c", GearID: "bike", Slot: BikeRight, BikePosition: BikeRight, Start: first}}
	if conflicts := BikeConflicts(r, Projection{}, p); len(conflicts) > 0 {
		t.Fatal(conflicts)
	}
	p.Timeline.Direct[0].BikePosition = BikeRight
	if conflicts := BikeConflicts(r, Projection{}, p); len(conflicts) != 1 || conflicts[0].Holder.ID != "bar" {
		t.Fatal(conflicts)
	}
	p.Timeline.Direct[0].BikePosition = BikeLeft
	p.Timeline.Effective = []Span{{PartID: "b", GearID: "bike", Start: later, Position: BikeRight}}
	if conflicts := BikeConflicts(r, Projection{}, p); len(conflicts) != 1 || conflicts[0].Holder.ID != "bike" || !conflicts[0].Start.Equal(later) {
		t.Fatal(conflicts)
	}
	if conflicts := BikeConflicts(r, p, p); len(conflicts) != 0 {
		t.Fatalf("unchanged old overlap: %+v", conflicts)
	}
	p.Timeline.Direct[2].End = later
	if conflicts := BikeConflicts(r, Projection{}, p); len(conflicts) > 0 {
		t.Fatal("touching boundaries", conflicts)
	}
}

func TestBikeAmbiguityEndsAtReinstallation(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	p := Projection{Definitions: map[Target]AssemblyDefinition{}}
	start := time.Unix(1, 0).UTC()
	for _, id := range []string{"a", "b"} {
		t := Target{PartTarget, id}
		p.Definitions[t] = baseDefinition(r, t, "bike.trigger", "")
		p.Timeline.Direct = append(p.Timeline.Direct, DirectSpan{PartID: id, GearID: "bike", Start: start})
	}
	if p.HasDuplicateBikePositions(r) || len(BikeConflicts(r, p, p)) > 0 {
		t.Fatal("unconfirmed legacy overlap blocked")
	}
	next := p
	next.Timeline.Direct = append([]DirectSpan(nil), p.Timeline.Direct...)
	next.Timeline.Direct[0].End = start.Add(time.Hour)
	reinstall := DirectSpan{PartID: "a", GearID: "bike", Start: start.Add(2 * time.Hour), BikePosition: BikeLeft, PositionReason: "mount"}
	next.Timeline.Direct = append(next.Timeline.Direct, reinstall)
	if conflicts := BikeConflicts(r, p, next); len(conflicts) != 1 || !conflicts[0].Start.Equal(reinstall.Start) {
		t.Fatalf("new installation escaped: %+v", conflicts)
	}
	next.Timeline.Direct[1].BikePosition = BikeLeft
	next.Timeline.Direct[1].GearID = ""
	next.Timeline.Direct[1].ParentID = "bar"
	next.Timeline.Effective = []Span{{PartID: "b", GearID: "bike", Position: BikeLeft, Start: start}}
	if !next.HasDuplicateBikePositions(r) {
		t.Fatal("archive with two confirmed left shifters accepted")
	}
}

func TestBikeSlotOmittedAfterCarrierMount(t *testing.T) {
	start := time.Unix(10, 0).UTC()
	at := start.Add(time.Hour)
	bike := Target{GearTarget, "bike"}
	bar := Target{PartTarget, "bar"}
	outer := AssemblyDefinition{Target: bike, Template: &catalog.WorkshopTemplate{Slots: []catalog.WorkshopSlot{{Key: "bars", Omits: []string{"remote"}}}}}
	p := Projection{Definitions: map[Target]AssemblyDefinition{bike: outer}}
	p.Lifecycle.direct = map[string][]DirectSpan{"bar": {{PartID: "bar", GearID: "bike", Slot: "bars", Start: at}}}
	d := DirectSpan{PartID: "a", ParentID: "bar", Slot: "remote", Start: start}
	if BikeSlotOmitted(p, bar, d.Slot, start) || !BikeSlotOmitted(p, bar, d.Slot, at) {
		t.Fatal("exclusion not scoped to the outer mounting")
	}
	if got, blocked := p.BikeOmission(d); !blocked || !got.Equal(at) {
		t.Fatalf("missing later exclusion at %v", got)
	}
	d.End = at
	if _, blocked := p.BikeOmission(d); blocked {
		t.Fatal("touching boundary")
	}
}

func TestBikeNamedSlotCannotBackdateUsage(t *testing.T) {
	start := time.Unix(10, 0).UTC()
	at := start.Add(time.Hour)
	old := Move{PartID: "a", GearID: "bike", Slot: BikeLeft}
	confirmed := old
	confirmed.BikePosition, confirmed.PositionReason = BikeLeft, "precision"
	r := gear.Schema.WorkshopCatalog()
	bike := Target{GearTarget, "bike"}
	trigger := Target{PartTarget, "a"}
	brake := Target{PartTarget, "b"}
	other := Move{PartID: "b", GearID: "bike", Slot: BikeRight}
	moved := other
	moved.Slot = BikeLeft
	h, err := replayAssemblies(r, r, []AssemblyChange{
		{ID: "old", At: start, Moves: []Move{old}},
		{ID: "clarify", At: at, Moves: []Move{confirmed}},
	}, map[Target]AssemblyDefinition{bike: baseDefinition(r, bike, "bike.road", "bike"), trigger: baseDefinition(r, trigger, "bike.trigger", "")}, nil, nil)
	timeline := h.Timeline
	if err != nil || len(timeline.Effective) != 2 || timeline.Effective[0].Position != "" || timeline.Effective[1].Position != BikeLeft || !timeline.Effective[1].Start.Equal(at) || timeline.Direct[0].Slot != BikeLeft || !timeline.Direct[1].MountedSince().Equal(start) {
		t.Fatalf("timeline %+v: %v", timeline, err)
	}
	h, err = replayAssemblies(r, r, []AssemblyChange{
		{ID: "brake", At: start, Moves: []Move{other}},
		{ID: "other", At: at, Moves: []Move{moved}},
	}, map[Target]AssemblyDefinition{bike: baseDefinition(r, bike, "bike.road", "bike"), brake: baseDefinition(r, brake, "bike.brake_lever", "")}, nil, nil)
	if err != nil || len(h.Timeline.Effective) != 2 || h.Timeline.Effective[0].Position != BikeRight || h.Timeline.Effective[1].Position != BikeLeft {
		t.Fatalf("unrelated local positions: %+v: %v", h.Timeline, err)
	}
}

func TestBikeRemotePlaces(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	bike := baseDefinition(r, Target{GearTarget, "bike"}, "bike.road", "bike")
	old := bike
	layout := r.Templates["bike"]
	old.Template = &layout
	bar := baseDefinition(r, Target{PartTarget, "bar"}, "bike.handlebar", "")
	frame := baseDefinition(r, Target{PartTarget, "frame"}, "bike.frame", "")
	remote := baseDefinition(r, Target{PartTarget, "remote"}, "bike.handlebar_remote", "")
	lever := baseDefinition(r, Target{PartTarget, "lever"}, "bike.trigger", "")
	for _, parent := range []AssemblyDefinition{bike, old, bar} {
		for _, position := range []string{BikeRemoteLeft, BikeRemoteRight} {
			p, ok := BikePlace(r, parent, remote, position, "")
			if !ok || p != position || !TakesSeveral(parent, remote, position) || TakesSeveral(parent, lever, position) {
				t.Fatalf("capacity at %s on %s", position, parent.TypeKey)
			}
			if _, ok := BikePlace(r, parent, lever, position, ""); ok {
				t.Fatal("shifter on a remote clamp")
			}
		}
		for _, slot := range []string{"", BikeRemote, BikeLeft, BikeRight} {
			if _, ok := BikePlace(r, parent, remote, slot, ""); ok {
				t.Fatalf("remote accepted at %q", slot)
			}
		}
	}
	for _, m := range []Move{
		{BikePosition: BikeRemoteLeft, PositionReason: "precision"},
		{BikePosition: BikeRemoteRight, PositionReason: "pair"},
		{BikePosition: BikeRemoteLeft, CorrectSide: true},
	} {
		if m.validBikePosition() {
			t.Fatalf("shifter semantics on remote: %+v", m)
		}
	}
	bar.Template = &catalog.WorkshopTemplate{Key: "personal.clamps", ComponentType: bar.TypeKey, Slots: []catalog.WorkshopSlot{
		{Key: BikeRemoteLeft, ComponentType: remote.TypeKey},
		{Key: "many", ComponentType: remote.TypeKey, Multiple: true},
		{Key: "other", ComponentType: lever.TypeKey},
	}}
	if len(BikeSlots(r, bar)) != 0 || TakesSeveral(bar, remote, BikeRemoteLeft) || !TakesSeveral(bar, remote, "many") {
		t.Fatal("personal layout lost its capacity")
	}
	if p, ok := BikePlace(r, bar, remote, BikeRemoteLeft, BikeRemoteRight); !ok || p != BikeRemoteRight {
		t.Fatal("custom name overrode explicit side")
	}
	frame.Template = &catalog.WorkshopTemplate{Key: "personal.frame", ComponentType: frame.TypeKey, Slots: bar.Template.Slots}
	for _, tc := range []struct {
		parent         AssemblyDefinition
		slot, position string
	}{
		{bar, BikeRemoteLeft, ""}, {bar, BikeRemoteRight, BikeRemoteRight}, {bar, "other", BikeRemoteRight},
		{bar, "many", BikeRight}, {frame, "many", BikeRemoteLeft}, {bike, BikeRemoteLeft, BikeRemoteRight},
	} {
		if _, ok := BikePlace(r, tc.parent, remote, tc.slot, tc.position); ok {
			t.Errorf("accepted %s at %q / %q", tc.parent.TypeKey, tc.slot, tc.position)
		}
	}
}

func TestBikeRemoteFunctionValues(t *testing.T) {
	c := gear.NewAccountCatalog(gear.Schema)
	for _, values := range []any{[]any{"fork", "fork"}, []any{"unknown"}, "shock"} {
		if _, err := ResolveIdentity(c, Target{PartTarget, "remote"}, IdentityInput{
			TypeKey: "bike.handlebar_remote", Name: "Remote", Attributes: map[string]any{"bike.remote_functions": values},
		}); err == nil {
			t.Fatalf("accepted functions %v", values)
		}
	}
}

func TestBikeRemoteMoveValues(t *testing.T) {
	part := Target{PartTarget, "lever"}
	move := func(m Move) Operation {
		m.PartID = part.ID
		return shifterOperation(t, 2, "mount", 20, "move", part, Effects{Moves: []Move{m}})
	}
	for _, m := range []Move{
		{GearID: "bike", RemoteFunctions: []any{"fork", "fork"}},
		{GearID: "bike", RemoteFunctions: []any{"unknown"}},
		{RemoteFunctions: []any{}},
	} {
		if _, err := DecodeEffects(move(m)); err == nil {
			t.Errorf("accepted invalid remote move: %+v", m)
		}
	}
	create := shifterOperation(t, 1, "create", 10, "create", part, shifterIdentity(t, part, "Lever", "left", 1))
	m := Move{GearID: "bike", BikePosition: BikeLeft, PositionReason: "mount"}
	if _, err := Replay([]Operation{create, move(m)}); err != nil {
		t.Fatal(err)
	}
	m.RemoteFunctions = []any{"fork"}
	if _, err := Replay([]Operation{create, move(m)}); err == nil {
		t.Fatal("accepted remote functions on a shifter")
	}
}
