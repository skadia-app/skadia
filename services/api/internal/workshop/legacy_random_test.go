package workshop

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

var sharedAccountCatalog = sync.OnceValue(func() gear.AccountCatalog { return gear.NewAccountCatalog(gear.Schema) })

// takeOverSided does the same for parts that record whether they are the
// front or the rear one.
func takeOverSided(e LegacyEvidence, types, sides map[string]string, rows ...Assignment) ([]Operation, Projection, error) {
	report, err := ReconcileLegacy(legacyAt(28), e, rows)
	if err != nil {
		return nil, Projection{}, fmt.Errorf("reconcile: %w", err)
	}
	defs := map[Target]AssemblyDefinition{}
	for _, item := range e.Items {
		if typ := types[item.Target.ID]; typ != "" && item.confirmed() {
			var attributes map[string]any
			if side := sides[item.Target.ID]; side != "" {
				attributes = map[string]any{"position.front_rear": side}
			}
			defs[item.Target] = LegacyDefinition(sharedAccountCatalog(), item.Target, typ, "", attributes)
		}
	}
	if err := report.Assemble(sharedAccountCatalog().WorkshopCatalog(), defs); err != nil {
		return nil, Projection{}, fmt.Errorf("assemble: %w", err)
	}
	for _, target := range slices.SortedFunc(maps.Keys(defs), compareTargets) {
		report.Inventory = append(report.Inventory, Identity{Name: target.ID, TypeKey: defs[target].TypeKey, Condition: "used", Definition: defs[target]})
	}
	data, err := json.Marshal(Effects{Legacy: &report.Takeover, Zone: "Europe/Berlin"})
	if err != nil {
		return nil, Projection{}, err
	}
	history := []Operation{{Kind: "takeover", ID: "op1", RequestID: "takeover", Sequence: 1, Source: "legacy", At: report.At, Version: 1, Target: Target{"account", "me"}, Data: data}}
	p, err := Replay(history)
	return history, p, err
}

// A tire on the bike and another one in its front wheel cannot both have been
// the front one. The older records never compared the two: the one on the bike
// stays there without a position, and the review asks about it.
func TestLegacyTiresAtOnePosition(t *testing.T) {
	types := map[string]string{"g1": "bike.road", "chain": "bike.chain", "chain2": "bike.chain", "wheel": "bike.wheel", "inner": "bike.tire", "direct": "bike.tire"}
	for _, first := range []string{"inner", "direct"} {
		e := LegacyEvidence{Items: []LegacyItem{legacyItem("g1", "", "")}}
		for _, id := range []string{"chain", "chain2", "wheel", "inner", "direct"} {
			item := legacyItem(id, "g1", "")
			if item.InstalledAt = legacyAt(3); id == first {
				item.InstalledAt = legacyAt(2)
			}
			if id == "inner" {
				item.ParentID = "wheel"
			}
			e.Items = append(e.Items, item)
		}
		e.Rotations = []LegacyRotation{{ID: "rotation", GearID: "g1", Name: "Chains"}}
		e.Members = []LegacyMember{{ID: "m1", GroupID: "rotation", PartID: "chain", Position: 1, Active: new(false), LastSwappedAt: legacyAt(10)},
			{ID: "m2", GroupID: "rotation", PartID: "chain2", Position: 2, Active: new(true)}}
		history, p, err := takeOverSided(e, types, map[string]string{"wheel": "front", "direct": "front"})
		if err == nil {
			err = p.CheckPlaces(p, history, PlannedEntries{})
		}
		if err != nil {
			t.Errorf("%s first: %v", first, err)
			continue
		}
		i := slices.IndexFunc(p.Timeline.Direct, func(s DirectSpan) bool { return s.PartID == "direct" })
		if s := p.Timeline.Direct[i]; s.GearID != "g1" || s.Slot != "" || !s.End.IsZero() {
			t.Errorf("%s first: the tire on the bike is at %+v", first, s)
		}
		if !slices.ContainsFunc(p.Legacy.Conflicts, func(c LegacyConflict) bool { return c.Target.ID == "direct" && c.Code == "slot_conflict" }) ||
			slices.ContainsFunc(p.Legacy.Conflicts, func(c LegacyConflict) bool { return c.Target.ID == "inner" && c.Code == "slot_conflict" }) {
			t.Errorf("%s first: conflicts %+v", first, p.Legacy.Conflicts)
		}
	}
}
