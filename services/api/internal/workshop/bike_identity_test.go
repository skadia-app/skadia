package workshop

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

func shifterOperation(t *testing.T, seq int64, id string, at int64, kind string, target Target, effect Effects) Operation {
	t.Helper()
	data, err := json.Marshal(effect)
	if err != nil {
		t.Fatal(err)
	}
	return Operation{ID: id, RequestID: id, Sequence: seq, At: time.Unix(at, 0), Kind: kind, Target: target, Data: data, Source: "manual", Version: 1}
}

func shifterIdentity(t *testing.T, target Target, name, side string, quantity int) Effects {
	t.Helper()
	attrs := map[string]any{}
	if side != "" {
		attrs["position.left_right"] = side
	}
	if quantity != 0 {
		attrs["quantity"] = quantity
	}
	i, err := ResolveIdentity(gear.NewAccountCatalog(gear.Schema), target, IdentityInput{
		TypeKey: "bike.shift_lever", Name: name, Notes: "Notes " + name, Condition: "used", Attributes: attrs,
	})
	if err != nil {
		t.Fatal(err)
	}
	return Effects{Identity: &i}
}

func checkShifter(t *testing.T, p Projection, target Target, at int64, name, side string, quantity float64) {
	t.Helper()
	i, d := p.IdentityAt(target, time.Unix(at, 0)), p.DefinitionAt(target, time.Unix(at, 0))
	if i == nil || i.Name != name || i.Notes != "Notes "+name || !reflect.DeepEqual(i.Definition, d) {
		t.Fatalf("at %d: unexpected identity %+v or definition %+v", at, i, d)
	}
	if d.Options["position.left_right"] != side || d.Numbers["quantity"] != quantity {
		t.Fatalf("at %d: options %v, numbers %v, want %q and %g", at, d.Options, d.Numbers, side, quantity)
	}
	want := map[string]any{}
	if side != "" {
		want["position.left_right"] = side
	}
	if quantity != 0 {
		want["quantity"] = quantity
	}
	if len(want) != len(i.Attributes) || len(want) > 0 && !reflect.DeepEqual(i.Attributes, want) {
		t.Fatalf("at %d: attributes %v, want %v", at, i.Attributes, want)
	}
	if at == 100 && (i != p.Identities[target] || !reflect.DeepEqual(d, p.Definitions[target])) {
		t.Fatalf("latest identity and assembly diverge: %+v, %+v", p.Identities[target], p.Definitions[target])
	}
}

func TestBikeIdentityPairBackdateAndUndo(t *testing.T) {
	part := Target{PartTarget, "lever"}
	replacement := Target{PartTarget, "replacement"}
	pair := shifterIdentity(t, part, "Original", "", 2)
	history := []Operation{
		shifterOperation(t, 1, "original", 30, "create", part, pair),
		shifterOperation(t, 2, "replacement", 20, "create", replacement, shifterIdentity(t, replacement, "Replacement", "", 0)),
		shifterOperation(t, 3, "rename", 40, "edit", part, shifterIdentity(t, part, "Renamed", "", 2)),
		shifterOperation(t, 4, "split", 20, "move", replacement, Effects{Moves: []Move{
			{PartID: replacement.ID, GearID: "bike", BikePosition: BikeRight, PositionReason: "mount"},
			{PartID: part.ID, GearID: "bike", BikePosition: BikeLeft, PositionReason: "pair"},
		}}),
		shifterOperation(t, 5, "notes", 50, "edit", part, shifterIdentity(t, part, "Updated", "left", 1)),
	}
	p, err := Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	checkShifter(t, p, part, 19, "Original", "", 2)
	checkShifter(t, p, part, 20, "Original", "left", 1)
	checkShifter(t, p, part, 30, "Original", "left", 1)
	checkShifter(t, p, part, 40, "Renamed", "left", 1)
	checkShifter(t, p, part, 100, "Updated", "left", 1)
	checkShifter(t, p, replacement, 100, "Replacement", "", 0)
	if before := p.IdentityBefore(history[2]); before == nil || before.Definition.Numbers["quantity"] != 1 {
		t.Fatalf("metadata before rename: %+v", before)
	}
	for _, op := range history {
		original, err := DecodeEffects(op)
		if err != nil || !reflect.DeepEqual(p.journal.effects[op.ID], original) {
			t.Fatalf("journal payload %s changed: %v", op.ID, err)
		}
	}
	cancel := shifterOperation(t, 6, "cancel", 60, "cancel", replacement, Effects{})
	cancel.Supersedes = "split"
	p, err = Replay(append(history, cancel))
	if err != nil {
		t.Fatal(err)
	}
	checkShifter(t, p, part, 40, "Renamed", "", 2)
	checkShifter(t, p, part, 100, "Updated", "", 2)
}

func TestBikeIdentityIndependentEdits(t *testing.T) {
	part := Target{PartTarget, "lever"}
	history := []Operation{
		shifterOperation(t, 1, "original", 1, "create", part, shifterIdentity(t, part, "Original", "right", 2)),
		shifterOperation(t, 2, "quantity", 30, "edit", part, shifterIdentity(t, part, "Count", "right", 3)),
		shifterOperation(t, 3, "clear", 40, "edit", part, shifterIdentity(t, part, "Clear", "", 3)),
		shifterOperation(t, 4, "split", 20, "move", part, Effects{Moves: []Move{{PartID: part.ID, GearID: "bike", BikePosition: BikeLeft, PositionReason: "pair"}}}),
		shifterOperation(t, 5, "side", 50, "move", part, Effects{Moves: []Move{{PartID: part.ID, GearID: "bike", BikePosition: BikeRight, CorrectSide: true}}}),
		shifterOperation(t, 6, "explicit", 60, "edit", part, shifterIdentity(t, part, "Explicit", "left", 2)),
	}
	p, err := Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	checkShifter(t, p, part, 20, "Original", "left", 1)
	checkShifter(t, p, part, 30, "Count", "left", 3)
	checkShifter(t, p, part, 40, "Clear", "", 3)
	checkShifter(t, p, part, 50, "Clear", "right", 3)
	checkShifter(t, p, part, 100, "Explicit", "left", 2)
}

func TestBikeIdentityLegacyCorrectionAndCancellation(t *testing.T) {
	part := Target{PartTarget, "lever"}
	original := *shifterIdentity(t, part, "Original", "right", 0).Identity
	original.Fields, original.OptionSets = nil, nil
	legacy := &Takeover{At: time.Unix(10, 0), Inventory: []Identity{original}}
	start := shifterOperation(t, 1, "start", 10, "takeover", Target{"account", "owner"}, Effects{Legacy: legacy, Zone: "UTC"})
	start.Source = "legacy"
	move := Move{PartID: part.ID, GearID: "bike", BikePosition: BikeLeft, PositionReason: "precision", CorrectSide: true}
	history := []Operation{
		start,
		shifterOperation(t, 2, "rename", 50, "edit", part, shifterIdentity(t, part, "Renamed", "right", 0)),
		shifterOperation(t, 3, "correct", 20, "move", part, Effects{Moves: []Move{move}}),
		shifterOperation(t, 4, "update", 70, "edit", part, shifterIdentity(t, part, "Updated", "left", 0)),
	}
	p, err := Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	checkShifter(t, p, part, 19, "Original", "right", 0)
	checkShifter(t, p, part, 20, "Original", "left", 0)
	checkShifter(t, p, part, 50, "Renamed", "left", 0)
	if e, err := DecodeEffects(start); err != nil || !reflect.DeepEqual(p.Legacy.Inventory, e.Legacy.Inventory) {
		t.Fatal("side correction mutated the original takeover")
	}
	correction := shifterOperation(t, 5, "redate", 60, "move", part, Effects{Moves: []Move{move}})
	correction.Supersedes = "correct"
	history = append(history, correction)
	p, err = Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	checkShifter(t, p, part, 50, "Renamed", "right", 0)
	checkShifter(t, p, part, 60, "Renamed", "left", 0)
	checkShifter(t, p, part, 100, "Updated", "left", 0)
	cancel := shifterOperation(t, 6, "cancel", 80, "cancel", part, Effects{})
	cancel.Supersedes = correction.ID
	p, err = Replay(append(history, cancel))
	if err != nil {
		t.Fatal(err)
	}
	checkShifter(t, p, part, 100, "Updated", "right", 0)
}

func TestBikeIdentitySameInstant(t *testing.T) {
	part := Target{PartTarget, "lever"}
	initial := shifterOperation(t, 1, "create", 20, "create", part, shifterIdentity(t, part, "Initial", "", 0))
	correct := shifterOperation(t, 2, "move", 20, "move", part, Effects{Moves: []Move{{PartID: part.ID, GearID: "bike", BikePosition: BikeLeft, CorrectSide: true}}})
	correct.BeforeID = initial.ID
	rename := shifterOperation(t, 3, "rename", 20, "edit", part, shifterIdentity(t, part, "Renamed", "", 0))
	rename.BeforeID = correct.ID
	p, err := Replay([]Operation{initial, correct, rename})
	if err != nil {
		t.Fatal(err)
	}
	checkShifter(t, p, part, 19, "Initial", "", 0)
	checkShifter(t, p, part, 100, "Renamed", "left", 0)
	if i := p.IdentityBefore(correct); i == nil || i.Name != "Renamed" || len(i.Attributes) != 0 {
		t.Fatalf("wrong predecessor for correction: %+v", i)
	}
}

func TestBikeIdentityExplicitReturnToPreviousValues(t *testing.T) {
	part := Target{PartTarget, "lever"}
	history := []Operation{
		shifterOperation(t, 1, "original", 1, "create", part, shifterIdentity(t, part, "Original", "right", 2)),
		shifterOperation(t, 2, "rename", 30, "edit", part, shifterIdentity(t, part, "Name", "right", 2)),
		shifterOperation(t, 3, "split", 20, "move", part, Effects{Moves: []Move{{PartID: part.ID, GearID: "bike", BikePosition: BikeLeft, PositionReason: "pair"}}}),
		// The same fields as in the rename, now entered against the split.
		shifterOperation(t, 4, "restore", 40, "edit", part, shifterIdentity(t, part, "Name", "right", 2)),
	}
	p, err := Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	checkShifter(t, p, part, 30, "Name", "left", 1)
	checkShifter(t, p, part, 100, "Name", "right", 2)
}
