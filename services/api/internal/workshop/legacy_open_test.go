package workshop

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// openPoints replays a takeover of the evidence followed by the entries and
// lists the review points that still need the user.
func openPoints(t *testing.T, e LegacyEvidence, rows []Assignment, entries func(*journal)) string {
	t.Helper()
	return openPointsWith(t, e, nil, nil, rows, entries)
}

// openPointsWith adds the rotations the takeover settled and the points it
// left about the others.
func openPointsWith(t *testing.T, e LegacyEvidence, rotations *RotationBaseline, points []LegacyConflict, rows []Assignment, entries func(*journal)) string {
	t.Helper()
	report, err := ReconcileLegacy(day(20), e, rows)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := &report.Takeover
	snapshot.Rotations = rotations
	snapshot.Conflicts = append(snapshot.Conflicts, points...)
	data, err := json.Marshal(Effects{Legacy: snapshot, Zone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	j := &journal{ops: []Operation{{ID: "op1", RequestID: "takeover", Sequence: 1, At: day(20), Kind: "takeover", Version: 1, Source: "legacy", Target: Target{"account", "me"}, Data: data}}}
	if entries != nil {
		entries(j)
	}
	p, err := Replay(j.ops)
	if err != nil {
		t.Fatal(err)
	}
	assignments, conflicts := p.Lifecycle.CheckAssignments(rows)
	uses, err := ResolveUsage(assignments, p.Timeline.Effective)
	if err != nil {
		t.Fatal(err)
	}
	review := p.NewLegacyReview(NewUsageIndex(uses, time.UTC), conflicts)
	var open []string
	for _, c := range slices.Concat(p.Legacy.Conflicts, p.Services.Conflicts) {
		if review.Open(c) {
			open = append(open, c.Code+":"+c.Target.ID)
		}
	}
	slices.Sort(open)
	return strings.Join(open, " ")
}

func legacyItems(parts ...LegacyItem) []LegacyItem {
	items := []LegacyItem{
		{Target: Target{GearTarget, "bike"}, State: "active", Review: "none"},
		{Target: Target{GearTarget, "other"}, State: "active", Review: "none"},
	}
	for _, p := range parts {
		p.Target.Kind, p.Review = PartTarget, "none"
		items = append(items, p)
	}
	return items
}

func legacyPart(id, state string) LegacyItem { return LegacyItem{Target: Target{ID: id}, State: state} }

// A point ends when the history answers everything it left open and returns
// when the answer is cancelled; a remaining gap keeps it.
func TestLegacyPointsFollowHistory(t *testing.T) {
	overlap := LegacyEvidence{Items: legacyItems(legacyPart("chain", "stored")), Locations: []LegacyLocation{
		{ID: "a", PartID: "chain", GearID: "bike", Start: day(1), End: day(10)},
		{ID: "b", PartID: "chain", GearID: "other", Start: day(5), End: day(15)},
	}}
	swap := LegacyEvidence{Items: legacyItems(legacyPart("old", "stored"), legacyPart("new", "active")), Swaps: []LegacySwap{
		{ID: "s", GearID: "bike", OldPartID: "old", NewPartID: "new", Slot: "chain", At: day(8)},
	}}
	swap.Items[3].GearID, swap.Items[3].Slot = "bike", "chain"
	on := func(gear, slot string) string {
		return `{"moves":[{"partId":"%","gearId":"` + gear + `","slot":"` + slot + `"}]}`
	}
	mount := func(j *journal, part, gear string, from, until int) {
		j.add("move", part, day(from), "", strings.ReplaceAll(on(gear, "chain"), "%", part))
		if until != 0 {
			j.add("move", part, day(until), "", `{"moves":[{"partId":"`+part+`"}]}`)
		}
	}
	for _, tc := range []struct {
		name     string
		evidence LegacyEvidence
		entries  func(*journal)
		want     string
	}{
		{"overlap", overlap, nil, "overlap:chain overlap:chain"},
		{"overlap answered", overlap, func(j *journal) { mount(j, "chain", "bike", 1, 5); mount(j, "chain", "other", 5, 15) }, ""},
		{"one mounting is wrong", overlap, func(j *journal) { mount(j, "chain", "bike", 1, 10) }, ""},
		{"gap before", overlap, func(j *journal) { mount(j, "chain", "bike", 3, 10) }, "overlap:chain"},
		{"earlier mounting", overlap, func(j *journal) { mount(j, "chain", "bike", -5, -2) }, "overlap:chain overlap:chain"},
		{"cancelled", overlap, func(j *journal) {
			mount(j, "chain", "bike", 1, 10)
			for _, op := range slices.Clone(j.ops[1:]) {
				j.add("cancel", "chain", op.At, op.ID, `{}`)
			}
		}, "overlap:chain overlap:chain"},
		{"no start", swap, nil, "missing_predecessor_start:old"},
		{"start", swap, func(j *journal) { mount(j, "old", "bike", 2, 8) }, ""},
		{"start elsewhere later", swap, func(j *journal) { mount(j, "old", "other", 9, 12) }, "missing_predecessor_start:old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := openPoints(t, tc.evidence, nil, tc.entries); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLegacyStatusAndBalancePointsFollowHistory(t *testing.T) {
	e := LegacyEvidence{Items: legacyItems()}
	stored, driven := 1000.0, 5000.0
	e.Items[0].State, e.Items[0].RetiredAt = "retired", day(5)
	e.Items[0].Values = map[Metric]*float64{DistanceM: &stored}
	rows := []Assignment{{AssignmentID: "x", ActivityID: "ride", GearID: "bike", RoleKey: "primary", StartedAt: day(10), DistanceM: &driven}}
	if got := openPoints(t, e, rows, nil); got != "activity_status_conflict:bike balance_conflict:bike" {
		t.Fatal(got)
	}
	gear := func(j *journal, kind string, n int, data string) {
		j.add(kind, "bike", day(n), "", data)
		j.ops[len(j.ops)-1].Target.Kind = GearTarget
	}
	if got := openPoints(t, e, rows, func(j *journal) { gear(j, "status", 7, `{"state":"active"}`) }); got != "balance_conflict:bike" {
		t.Fatal(got)
	}
	if got := openPoints(t, e, rows, func(j *journal) { gear(j, "opening", 20, `{"balances":{"distance_m":6000}}`) }); got != "activity_status_conflict:bike" {
		t.Fatal(got)
	}
	// The ride moved to other equipment since.
	if got := openPoints(t, e, rows, nil); got == "" {
		t.Fatal("no points")
	}
	moved := slices.Clone(rows)
	report, err := ReconcileLegacy(day(20), e, rows)
	if err != nil {
		t.Fatal(err)
	}
	moved[0].GearID = "other"
	p := Projection{Legacy: &report.Takeover}
	uses, err := ResolveUsage(moved, nil)
	if err != nil {
		t.Fatal(err)
	}
	review := p.NewLegacyReview(NewUsageIndex(uses, time.UTC), nil)
	for _, c := range p.Legacy.Conflicts {
		if review.Open(c) {
			t.Errorf("open %+v", c)
		}
	}
}

// cancelled takes back every entry after the takeover, the latest first.
func cancelled(entries func(*journal)) func(*journal) {
	return func(j *journal) {
		entries(j)
		for _, op := range slices.Backward(slices.Clone(j.ops[1:])) {
			j.add("cancel", op.Target.ID, op.At, op.ID, `{}`)
			j.ops[len(j.ops)-1].Target = op.Target
		}
	}
}

// The points about maintenance tasks follow from the records themselves: a
// corrected or removed record has none.
func TestLegacyServicePointsFollowHistory(t *testing.T) {
	e := LegacyEvidence{Items: legacyItems(legacyPart("chain", "stored")), Services: LegacyServices{Zone: "UTC",
		Intervals: []LegacyServiceInterval{
			{ID: "unclear", PartID: "chain", Name: "Clean", Metric: DistanceM, Limit: 1000},
			{ID: "broken", PartID: "chain", Name: "Oil", Metric: ElapsedDays, Limit: 1.5, Recurring: new(true)},
			{ID: "once", PartID: "chain", Name: "Fit", Metric: DistanceM, Limit: 1000, Recurring: new(false)},
		},
		Events: []LegacyServiceEvent{{ID: "e1", PartID: "chain", IntervalID: "once", At: day(3)}, {ID: "e2", PartID: "chain", IntervalID: "once", At: day(5)}},
	}}
	task := func(id, name, metric string) func(*journal) {
		return func(j *journal) {
			j.add("service", "chain", day(20), "", `{"service":{"legacy":{"kind":"gear_service_intervals","id":"`+id+`"},"task":{"name":"`+name+`","zone":"UTC","start":"2026-03-20T00:00:00Z","conditions":[{"metric":"`+metric+`","limit":100}]}}}`)
		}
	}
	all := "invalid_service_interval:chain repeated_service_completion:chain service_definition_incomplete:chain"
	for _, tc := range []struct {
		name    string
		entries func(*journal)
		want    string
	}{
		{"unclear repetition", task("unclear", "Clean", "distance_m"), "invalid_service_interval:chain repeated_service_completion:chain"},
		{"invalid interval", task("broken", "Oil", "elapsed_days"), "repeated_service_completion:chain service_definition_incomplete:chain"},
		{"removed entry", func(j *journal) {
			j.add("service", "chain", day(5), "", `{"service":{"legacy":{"kind":"gear_service_events","id":"e2"}}}`)
		}, "invalid_service_interval:chain service_definition_incomplete:chain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := openPoints(t, e, nil, nil); got != all {
				t.Errorf("before %q", got)
			}
			if got := openPoints(t, e, nil, tc.entries); got != tc.want {
				t.Errorf("after %q, want %q", got, tc.want)
			}
			if got := openPoints(t, e, nil, cancelled(tc.entries)); got != all {
				t.Errorf("cancelled %q", got)
			}
		})
	}
}

func TestRotationDismissalNamesOnlyItsPoint(t *testing.T) {
	op := Operation{ID: "op", Kind: "rotation", Target: Target{GearTarget, "bike"}}
	point := RotationPoint{LegacyReference{legacyRotationMember, "m"}, "rotation_order_unresolved"}
	if err := (&RotationChange{Kind: DismissRotation, Point: &point}).Validate(op); err != nil {
		t.Error(err)
	}
	cost := point
	cost.Code = "cost_date"
	for name, c := range map[string]RotationChange{
		"without a point":       {Kind: DismissRotation},
		"with settings":         {Kind: DismissRotation, Point: &point, Group: RotationGroup{Position: "chain"}},
		"about something else":  {Kind: DismissRotation, Point: &cost},
		"settings with a point": {Kind: DissolveRotation, Point: &point, Group: RotationGroup{ID: "g"}},
	} {
		if (&c).Validate(op) == nil {
			t.Errorf("accepted %s", name)
		}
	}
	change := RotationChange{Kind: DismissRotation, Point: &point}
	if err := change.Remap(func(kind, id string) (string, error) { return kind + "/" + id, nil }); err != nil || point.ID != "chain_rotation_members/m" {
		t.Errorf("remapped %+v: %v", point, err)
	}
}
