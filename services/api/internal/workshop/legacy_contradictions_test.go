package workshop

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// Older records kept the status, the place and the swaps of a part apart, so
// each could change without the others. The takeover keeps what they prove
// and asks about the rest; the answers of the review end each point.
func TestLegacyContradictionsBecomeReviewPoints(t *testing.T) {
	part := func(id, parent, slot, state string, from int) LegacyItem {
		item := legacyItem(id, "g1", slot)
		item.ParentID, item.State, item.InstalledAt = parent, state, legacyAt(from)
		item.Retired = new(state == StatusRetired)
		return item
	}
	on := func(gear string, item LegacyItem) LegacyItem {
		item.GearID = gear
		return item
	}
	removed := func(item LegacyItem, day int) LegacyItem {
		item.RemovedAt = legacyAt(day)
		return item
	}
	location := func(id, part, gear string, from, to int) LegacyLocation {
		l := LegacyLocation{ID: id, PartID: part, GearID: gear, Start: legacyAt(from)}
		if to != 0 {
			l.End = legacyAt(to)
		}
		return l
	}
	// The review sends a period of a mounting or since when a status applies.
	mounted := func(part, gear, parent, slot string, from, to int) func(*testing.T, *journal) {
		m := Mounting{PartID: part, GearID: gear, ParentID: parent, Slot: slot, From: legacyAt(from)}
		if to != 0 {
			m.Until = legacyAt(to)
		}
		return func(t *testing.T, j *journal) {
			p, err := Replay(j.ops)
			if err != nil {
				t.Fatal(err)
			}
			changes, findings, err := p.PlanMountings(j.ops, []Mounting{m}, legacyAt(30))
			if err != nil || len(changes) == 0 {
				t.Fatalf("mounting of %s: %v %+v", part, err, findings)
			}
			for _, c := range changes {
				j.add(c.Kind, c.PartID, c.At, c.Supersedes, string(c.Data))
			}
		}
	}
	status := func(part string, at int, state string) func(*testing.T, *journal) {
		return func(_ *testing.T, j *journal) { j.add("status", part, legacyAt(at), "", `{"state":"`+state+`"}`) }
	}
	typed := func(id, typ string) func(*testing.T, *journal) {
		return func(t *testing.T, j *journal) {
			target := Target{GearTarget, id}
			d := LegacyDefinition(sharedAccountCatalog(), target, typ, "", nil)
			data, err := json.Marshal(Effects{Identity: &Identity{Name: id, TypeKey: typ, Condition: "used", Definition: d}})
			if err != nil {
				t.Fatal(err)
			}
			j.add("edit", id, legacyAt(29), "", string(data))
			j.ops[len(j.ops)-1].Target = target
		}
	}
	type answers []func(*testing.T, *journal)
	for _, tc := range []struct {
		name     string
		evidence LegacyEvidence
		points   string
		spans    string
		answers  answers
	}{
		{"retired wheel names an active tire", LegacyEvidence{
			Items:     []LegacyItem{removed(part("wheel", "", "wheel_front", "retired", 1), 20), part("tire", "wheel", "tire", "active", 1)},
			Locations: []LegacyLocation{location("a", "wheel", "g1", 1, 20), location("b", "tire", "g1", 1, 0)},
		}, "parent_conflict:tire", "tire@g1/ 1-28, wheel retired 28, wheel@g1/ 1-20", answers{mounted("tire", "g1", "", "tire_front", 29, 0)}},
		{"swapped wheel names an active tire", LegacyEvidence{
			Items:     []LegacyItem{part("wheel", "", "wheel_front", "retired", 1), part("wheel2", "", "wheel_front", "active", 15), part("tire", "wheel", "tire", "active", 1)},
			Locations: []LegacyLocation{location("a", "wheel", "g1", 1, 0), location("b", "tire", "g1", 1, 0)},
			Swaps:     []LegacySwap{{ID: "s", GearID: "g1", OldPartID: "wheel", NewPartID: "wheel2", Slot: "wheel_front", At: legacyAt(15)}},
		}, "parent_conflict:tire", "tire@g1/ 1-28, wheel retired 15, wheel2@g1/wheel_front 15-, wheel@g1/wheel_front 1-15", answers{mounted("tire", "", "wheel2", "tire", 29, 0)}},
		{"chain swapped out, moved to another bike and back", LegacyEvidence{
			Items: []LegacyItem{removed(part("chain", "", "chain", "retired", 1), 10), part("chain2", "", "chain", "active", 10)},
			Locations: []LegacyLocation{location("a", "chain", "g1", 1, 15), location("b", "chain", "g2", 15, 18), location("c", "chain", "g1", 18, 0),
				location("d", "chain2", "g1", 10, 0)},
			Swaps: []LegacySwap{{ID: "s", GearID: "g1", OldPartID: "chain", NewPartID: "chain2", Slot: "chain", At: legacyAt(10)}},
		}, "mount_conflict:chain status_conflict:chain swap_conflict:chain", "chain retired 28, chain2@g1/chain 10-, chain@g2/ 15-18", answers{status("chain", 20, "retired"), mounted("chain", "g1", "", "chain", 1, 10), mounted("chain", "g1", "", "", 18, 20)}},
		{"stored tire in a retired wheel", LegacyEvidence{
			Items:     []LegacyItem{removed(part("wheel", "", "wheel_front", "retired", 1), 20), removed(part("tire", "wheel", "tire", "stored", 1), 20)},
			Locations: []LegacyLocation{location("a", "wheel", "g1", 1, 20), location("b", "tire", "g1", 1, 20)},
		}, "parent_conflict:tire", "tire@g1/ 1-20, wheel retired 28, wheel@g1/ 1-20", answers{mounted("tire", "g1", "", "tire_front", 29, 0)}},
		{"fill younger than the retirement of its wheel", LegacyEvidence{
			Items: []LegacyItem{removed(part("wheel", "", "wheel_front", "retired", 1), 12), part("wheel2", "", "wheel_front", "active", 12), part("sealant", "wheel", "sealant", "active", 14)},
			Swaps: []LegacySwap{{ID: "s", GearID: "g1", OldPartID: "wheel", NewPartID: "wheel2", Slot: "wheel_front", At: legacyAt(12)}},
			Fills: []string{"sealant"},
		}, "parent_conflict:sealant", "sealant@g1/ 14-28, wheel retired 12, wheel2@g1/wheel_front 12-, wheel@g1/wheel_front 1-12", answers{mounted("sealant", "", "wheel2", "sealant", 29, 0)}},
		{"third chain at the position of a rotation", LegacyEvidence{
			Items:     []LegacyItem{part("chain", "", "", "active", 1), part("chain2", "", "", "active", 1), part("chain3", "", "chain", "active", 5)},
			Rotations: []LegacyRotation{{ID: "r", GearID: "g1", Name: "Chains", IntervalKM: new(500.0)}},
			Members: []LegacyMember{{ID: "m1", GroupID: "r", PartID: "chain", Position: 1, Active: new(false), LastSwappedAt: legacyAt(9)},
				{ID: "m2", GroupID: "r", PartID: "chain2", Position: 2, Active: new(true)}},
		}, "", "chain2@g1/ 9-, chain3@g1/ 5-28, chain3@g1/chain 28-, chain@g1/ 1-9", nil},
		{"tire on the bike and in its wheel", LegacyEvidence{
			Items: []LegacyItem{part("wheel", "", "wheel_front", "active", 1), part("tire", "wheel", "tire", "active", 1), part("tire2", "", "tire_front", "active", 5),
				part("chain", "", "", "active", 1), part("chain2", "", "", "active", 1)},
			Rotations: []LegacyRotation{{ID: "r", GearID: "g1", Name: "Chains", IntervalKM: new(500.0)}},
			Members: []LegacyMember{{ID: "m1", GroupID: "r", PartID: "chain", Position: 1, Active: new(false), LastSwappedAt: legacyAt(9)},
				{ID: "m2", GroupID: "r", PartID: "chain2", Position: 2, Active: new(true)}},
		}, "slot_conflict:tire2", "chain2@g1/chain 9-, chain@g1/chain 1-9, tire2@g1/ 5-, tire@g1/ 1-28, tire@wheel/tire 28-, wheel@g1/ 1-28, wheel@g1/wheel_front 28-", answers{mounted("tire2", "g1", "", "tire_rear", 29, 0)}},
		{"tire in a sealant fill", LegacyEvidence{
			Items:     []LegacyItem{part("wheel", "", "wheel_front", "active", 1), part("sealant", "wheel", "sealant", "active", 1), part("tire", "sealant", "", "active", 5)},
			Locations: []LegacyLocation{location("b", "tire", "g1", 5, 0)},
			Fills:     []string{"sealant"},
		}, "parent_conflict:tire", "sealant@wheel/sealant 1-, tire@g1/ 5-28, wheel@g1/ 1-28, wheel@g1/wheel_front 28-", answers{mounted("tire", "", "wheel", "tire", 29, 0)}},
		{"chain on shoes, moved to its bike", LegacyEvidence{
			Items: []LegacyItem{on("shoes", part("chain", "", "", "active", 1)), legacyItem("shoes", "", "")},
		}, "unfit_place:chain", "chain@shoes/ 1-", answers{mounted("chain", "g1", "", "chain", 29, 0)}},
		{"chain on shoes that are a bike", LegacyEvidence{
			Items: []LegacyItem{on("shoes", part("chain", "", "", "active", 1)), legacyItem("shoes", "", "")},
		}, "unfit_place:chain", "chain@shoes/ 1-", answers{typed("shoes", "bike.road")}},
		{"wheel with its tire on a bottle of sealant", LegacyEvidence{
			Items: []LegacyItem{on("bottle", part("wheel", "", "", "active", 1)), on("bottle", part("tire", "wheel", "", "active", 1)), legacyItem("bottle", "", "")},
		}, "unfit_place:tire unfit_place:wheel", "tire@bottle/ 1-28, tire@wheel/tire 28-, wheel@bottle/ 1-", answers{typed("bottle", "bike.road")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.evidence.Items = append(tc.evidence.Items, legacyItem("g1", "", ""), legacyItem("g2", "", ""))
			history, p, err := takeOver(tc.evidence, legacyTypes)
			if err != nil {
				t.Fatal(err)
			}
			open := func(p Projection) string {
				var codes []string
				for _, c := range p.Legacy.Conflicts {
					if legacyPointOpen(t, p, c, nil) {
						codes = append(codes, c.Code+":"+c.Target.ID)
					}
				}
				slices.Sort(codes)
				return strings.Join(codes, " ")
			}
			if got := open(p); got != tc.points {
				t.Errorf("points\n got %q\nwant %q", got, tc.points)
			}
			if got := legacySpans(p); got != tc.spans {
				t.Errorf("mountings\n got %q\nwant %q", got, tc.spans)
			}
			j := &journal{ops: history}
			for _, answer := range tc.answers {
				answer(t, j)
			}
			after, err := Replay(j.ops)
			if err != nil {
				t.Fatal(err)
			}
			if p.Assembly.Blocked() || after.Assembly.Blocked() {
				t.Errorf("refused: %+v", after.Assembly.Issues)
			}
			if got := open(after); len(tc.answers) > 0 && got != "" {
				t.Errorf("open after the answer: %s", got)
			}
		})
	}
}

// The takeover only knows that a part was retired by then. The date the user
// gives replaces that, whether it lies before, at or after the takeover.
func TestLegacyUndatedRetirementTakesTheStatedDate(t *testing.T) {
	chain := legacyItem("chain", "g1", "")
	chain.State, chain.Retired = StatusRetired, new(true)
	history, p, err := takeOver(LegacyEvidence{Items: []LegacyItem{legacyItem("g1", "", ""), chain}}, legacyTypes)
	if err != nil {
		t.Fatal(err)
	}
	if got := legacySpans(p); got != "chain retired 28" {
		t.Fatalf("taken over as %q", got)
	}
	for _, day := range []int{12, 28, 30} {
		j := &journal{ops: slices.Clone(history)}
		j.add("status", "chain", legacyAt(day), "", `{"state":"retired"}`)
		if p, err = Replay(j.ops); err != nil {
			t.Fatalf("retired on day %d: %v", day, err)
		}
		if got := legacySpans(p); got != fmt.Sprint("chain retired ", day) {
			t.Errorf("retired on day %d: %q", day, got)
		}
		j.add("status", "chain", legacyAt(31), "", `{"state":"stored"}`)
		if _, err = Replay(j.ops); err != nil {
			t.Errorf("stored again after day %d: %v", day, err)
		}
	}
}

// legacySpans lists the mountings and retirements by day.
func legacySpans(p Projection) string {
	day := func(at time.Time) string {
		if at.IsZero() {
			return ""
		}
		return fmt.Sprint(at.Day())
	}
	var out []string
	for _, d := range p.Timeline.Direct {
		out = append(out, fmt.Sprintf("%s@%s%s/%s %s-%s", d.PartID, d.GearID, d.ParentID, d.Slot, day(d.Start), day(d.End)))
	}
	for _, s := range p.Statuses {
		if s.State == StatusRetired {
			out = append(out, s.Target.ID+" retired "+day(s.At))
		}
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}
