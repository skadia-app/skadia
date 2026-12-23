package workshop

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

// legacyTypes gives the parts of the generated accounts a type.
var legacyTypes = map[string]string{"g1": "bike.road", "g2": "bike.mtb", "wheel": "bike.wheel", "wheel2": "bike.wheel",
	"tire": "bike.tire", "sealant": "bike.tubeless_sealant", "chain": "bike.chain", "chain2": "bike.chain", "chain3": "bike.chain", "cassette": "bike.cassette", "cassette2": "bike.cassette", "tire2": "bike.tire",
	"shoes": "shoes.cycling.road", "bottle": "bike.consumable.tire_sealant"}

var sharedAccountCatalog = sync.OnceValue(func() gear.AccountCatalog { return gear.NewAccountCatalog(gear.Schema) })

// takeOver plans the takeover of an account the way the commit does and
// replays it.
func takeOver(e LegacyEvidence, types map[string]string, rows ...Assignment) ([]Operation, Projection, error) {
	return takeOverSided(e, types, nil, rows...)
}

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

// randomLegacy generates an account whose records contradict each other in
// every way the older tables allow, and the sides its wheels and tires name.
func randomLegacy(r *rand.Rand) (LegacyEvidence, map[string]string, []Assignment) {
	pick := func(s ...string) string { return s[r.IntN(len(s))] }
	// at is a day of the account, or none in the given share of tenths.
	at := func(none int) time.Time {
		if r.IntN(10) < none {
			return time.Time{}
		}
		return legacyAt(1 + r.IntN(27))
	}
	state := func(item *LegacyItem) {
		item.State = pick("active", "active", "active", "stored", "retired")
		item.Retired = new(item.State == "retired" != (r.IntN(20) == 0))
	}
	var e LegacyEvidence
	for _, id := range []string{"g1", "g2", "shoes", "bottle"} {
		item := legacyItem(id, "", "")
		state(&item)
		if item.State == "retired" {
			item.RetiredAt = at(3)
		}
		e.Items = append(e.Items, item)
	}
	// The position on the gear, in an assembly, and one that does not fit.
	slots := map[string][3]string{"wheel": {"wheel_front", "", "hub"}, "wheel2": {"wheel_rear", "", "wheel_front"}, "tire": {"tire_front", "tire", "tire_rear"},
		"sealant": {"", "sealant", "tire_front"}, "chain": {"chain", "", "drivetrain"}, "chain2": {"chain", "", "belt"}, "chain3": {"chain", "", "chain"}, "cassette": {"drivetrain", "cassette", "chain"}, "cassette2": {"drivetrain", "cassette", "drivetrain"}, "tire2": {"tire_rear", "tire", "tire_front"}}
	slot := func(id string, assembly bool) string {
		switch {
		case r.IntN(12) == 0:
			return slots[id][2]
		case assembly:
			return slots[id][1]
		}
		return slots[id][0]
	}
	parts := []string{"wheel", "wheel2", "tire", "sealant", "chain", "chain2", "chain3", "cassette", "cassette2", "tire2"}
	for _, id := range parts {
		item := legacyItem(id, pick("g1", "g1", "g2"), "")
		if r.IntN(20) == 0 {
			item.GearID = pick("shoes", "bottle")
		}
		state(&item)
		item.InstalledAt = at(3)
		if item.State != "active" {
			item.RemovedAt = at(4)
		}
		if id != "wheel" && id != "wheel2" && r.IntN(3) == 0 {
			item.ParentID = pick("wheel", "wheel2", "wheel", "wheel2", "tire", "sealant")
		}
		if r.IntN(2) == 0 {
			item.Slot = slot(id, item.ParentID != "")
		}
		if r.IntN(30) == 0 {
			item.Review = "pending_review"
		}
		e.Items = append(e.Items, item)
		if r.IntN(3) != 0 {
			continue
		}
		start := at(0)
		for n := range 1 + r.IntN(3) {
			l := LegacyLocation{ID: fmt.Sprint(id, n), PartID: id, GearID: pick("g1", "g2"), Start: start}
			if r.IntN(3) > 0 {
				l.End = start.AddDate(0, 0, 1+r.IntN(8))
			}
			e.Locations = append(e.Locations, l)
			// Mostly one after the other, as a transfer writes them.
			if start = l.End; l.End.IsZero() || r.IntN(4) == 0 {
				start = at(0)
			}
		}
	}
	for n := range max(0, r.IntN(6)-2) {
		id := pick(parts...)
		e.Swaps = append(e.Swaps, LegacySwap{ID: fmt.Sprint("swap", n), GearID: pick("g1", "g2"), OldPartID: id, NewPartID: pick(append(parts, "gone")...), Slot: cmp.Or(slot(id, false), "hub"), At: at(0)})
	}
	if r.IntN(2) == 0 {
		e.Rotations = []LegacyRotation{{ID: "rotation", GearID: "g1", Name: "Chains", IntervalKM: new(500.0)}}
		swapped := at(0)
		for i, id := range []string{"chain", "chain2"} {
			m := LegacyMember{ID: "member" + id, GroupID: "rotation", PartID: id, Position: i + 1, Active: new(i == 1)}
			if i == 0 {
				m.LastSwappedAt = swapped
			}
			if r.IntN(3) == 0 {
				m.Active, m.LastSwappedAt = new(r.IntN(2) == 0), at(3)
			}
			e.Members = append(e.Members, m)
			if r.IntN(3) == 0 {
				continue
			}
			for j := range e.Items {
				if item := &e.Items[j]; item.Target.ID == id {
					item.GearID, item.ParentID, item.Slot, item.State, item.Retired, item.RemovedAt = "g1", "", "", "active", nil, time.Time{}
				}
			}
		}
	}
	e.Fills = []string{"sealant"}
	var rides []Assignment
	for n := range r.IntN(8) {
		rides = append(rides, Assignment{AssignmentID: fmt.Sprint(n), ActivityID: fmt.Sprint("ride", n), GearID: pick("g1", "g2"), RoleKey: "primary",
			StartedAt: legacyAt(1 + r.IntN(27)).Add(time.Hour), DistanceM: new(float64(1000 * r.IntN(50)))})
	}
	for i := range e.Items {
		if r.IntN(3) == 0 {
			e.Items[i].Values = map[Metric]*float64{DistanceM: new(1000.1 * float64(r.IntN(200)-10))}
		}
	}
	sides := map[string]string{}
	for _, id := range []string{"wheel", "wheel2", "tire", "tire2"} {
		sides[id] = pick("", "front", "front", "rear")
	}
	// Often one of the tires sits in a wheel of the bike the other is on, which
	// has a layout for its rotation.
	if len(e.Rotations) > 0 && r.IntN(2) == 0 {
		inside, side := pick("tire", "tire2"), pick("front", "rear")
		sides["wheel"], sides["tire"], sides["tire2"] = side, side, side
		sides[inside] = pick("", side)
		for i := range e.Items {
			switch item := &e.Items[i]; item.Target.ID {
			case "wheel", "tire", "tire2":
				item.GearID, item.State, item.Retired, item.RemovedAt = "g1", "active", nil, time.Time{}
				item.Review, item.InstalledAt = "none", at(0)
				if item.ParentID = ""; item.Target.ID == inside {
					item.ParentID = "wheel"
				}
				if r.IntN(2) == 0 {
					item.Slot = ""
				}
				e.Locations = slices.DeleteFunc(e.Locations, func(l LegacyLocation) bool { return l.PartID == item.Target.ID })
				e.Swaps = slices.DeleteFunc(e.Swaps, func(s LegacySwap) bool { return s.OldPartID == item.Target.ID || s.NewPartID == item.Target.ID })
			default:
				item.Slot = "" // One that does not fit keeps the bike from a layout.
			}
		}
	}
	return e, sides, rides
}

// No contradiction in the older records may keep an account from its
// takeover: every generated account replays without a finding that would
// refuse it. The points about a status or an assembly take the answer the
// review offers and end with it.
func TestLegacyTakeoverAlwaysReplays(t *testing.T) {
	const accounts = 400
	answered, shared := map[string]int{}, 0
	for seed := range uint64(accounts) {
		e, sides, rides := randomLegacy(rand.New(rand.NewPCG(seed, 1)))
		history, p, err := takeOverSided(e, legacyTypes, sides, rides...)
		if err != nil {
			t.Errorf("account %d: %v", seed, err)
			continue
		}
		if p.Assembly.Blocked() {
			t.Errorf("account %d: refused for %+v", seed, slices.DeleteFunc(p.Assembly.Issues, func(i AssemblyIssue) bool { return !i.Blocking }))
		}
		// Nothing leaves its place without a question.
		if err := p.CheckPlaces(p, history, PlannedEntries{}); err != nil {
			t.Errorf("account %d: %v", seed, err)
		}
		if slices.ContainsFunc(p.Legacy.Conflicts, func(c LegacyConflict) bool { return c.Code == "slot_conflict" && sides[c.Target.ID] != "" }) {
			shared++
		}
		for _, c := range p.Legacy.Conflicts {
			if c.Target.Kind != PartTarget || c.Code != "status_conflict" && c.Code != "parent_conflict" {
				continue
			}
			if !legacyPointOpen(t, p, c, rides) {
				t.Errorf("account %d: %s of %s is closed from the start", seed, c.Code, c.Target.ID)
			}
			after, err := answerLegacyPoint(history, p, c)
			if err != nil {
				t.Errorf("account %d: %s of %s: %v", seed, c.Code, c.Target.ID, err)
			} else if legacyPointOpen(t, after, c, rides) {
				t.Errorf("account %d: %s of %s stays open", seed, c.Code, c.Target.ID)
			}
			answered[c.Code]++
		}
	}
	if answered["status_conflict"] == 0 || answered["parent_conflict"] == 0 || shared < accounts/20 {
		t.Errorf("answered %v, %d with a shared position", answered, shared)
	}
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

// answerLegacyPoint records what the review asks for: since when the status
// applies, or where the part is mounted since.
func answerLegacyPoint(history []Operation, p Projection, c LegacyConflict) (Projection, error) {
	j := journal{ops: slices.Clone(history)}
	part := c.Target.ID
	i := slices.IndexFunc(p.Legacy.Evidence.Items, func(i LegacyItem) bool { return i.Target == c.Target })
	item := p.Legacy.Evidence.Items[i]
	if c.Code == "parent_conflict" {
		now := p.Legacy.At.AddDate(0, 0, 2)
		m := Mounting{PartID: part, GearID: item.GearID, From: now.AddDate(0, 0, -1)}
		if item.State == StatusRetired {
			m.From, m.Until = legacyAt(1).Add(-time.Hour), legacyAt(1)
		}
		changes, findings, err := p.PlanMountings(history, []Mounting{m}, now)
		if err != nil || len(changes) == 0 {
			return p, fmt.Errorf("no change planned: %v %+v", err, findings)
		}
		for _, change := range changes {
			j.add(change.Kind, change.PartID, change.At, change.Supersedes, string(change.Data))
		}
		return Replay(j.ops)
	}
	state, at := StatusStored, legacyAt(1)
	if item.State == StatusRetired {
		state = StatusRetired
	}
	for _, d := range p.Timeline.Direct {
		if d.PartID != part && d.ParentID != part {
			continue
		}
		for _, edge := range []time.Time{d.Start, d.End} {
			if edge.After(at) {
				at = edge
			}
		}
	}
	j.add("status", part, at, "", `{"state":"`+state+`"}`)
	return Replay(j.ops)
}

func legacyPointOpen(t *testing.T, p Projection, c LegacyConflict, rows []Assignment) bool {
	t.Helper()
	assignments, conflicts := p.Lifecycle.CheckAssignments(rows)
	uses, err := ResolveUsage(assignments, p.Timeline.Effective)
	if err != nil {
		t.Fatal(err)
	}
	return p.NewLegacyReview(NewUsageIndex(uses, time.UTC), conflicts).Open(c)
}
