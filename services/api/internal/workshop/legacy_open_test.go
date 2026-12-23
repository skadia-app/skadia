package workshop

import (
	"cmp"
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

// The mounting or membership a rotation point asks for ends it, not only an
// edit of the rotation itself.
func TestLegacyRotationPointsFollowHistory(t *testing.T) {
	member := func(id, group, part string, position int, active bool, swapped int) LegacyMember {
		m := LegacyMember{ID: id, GroupID: group, PartID: part, Position: position, Active: new(active)}
		if swapped != 0 {
			m.LastSwappedAt = day(swapped)
		}
		return m
	}
	chain := func(id string) LegacyItem {
		return LegacyItem{Target: Target{ID: id}, State: "active", GearID: "bike", Slot: "chain", InstalledAt: day(1)}
	}
	swap := func(j *journal, at int, on, off string) {
		moves := []string{}
		if off != "" {
			moves = append(moves, `{"partId":"`+off+`"}`)
		}
		if on != "" {
			moves = append(moves, `{"partId":"`+on+`","gearId":"bike","slot":"chain"}`)
		}
		j.add("move", cmp.Or(on, off), day(at), "", `{"moves":[`+strings.Join(moves, ",")+`]}`)
	}
	settled := func(ids ...string) *RotationBaseline {
		return &RotationBaseline{At: day(20), Groups: []RotationGroup{{ID: "g", GearID: "bike", Position: "chain", Legacy: true, MemberIDs: ids}}}
	}
	// a and b were swapped more than once: the mountings of days 1 to 5 are open.
	wrapped := LegacyEvidence{Items: legacyItems(chain("a"), chain("b")), Rotations: []LegacyRotation{{ID: "g", GearID: "bike"}},
		Members: []LegacyMember{member("ma", "g", "a", 1, false, 7), member("mb", "g", "b", 2, true, 5)}}
	// Both chains count as active.
	both := LegacyEvidence{Items: legacyItems(chain("a"), chain("b")), Rotations: wrapped.Rotations,
		Members: []LegacyMember{member("ma", "g", "a", 1, true, 0), member("mb", "g", "b", 2, true, 0)}}
	both.Items[3].GearID, both.Items[3].Slot, both.Items[3].State = "", "", "stored"
	both.Items[3].InstalledAt = time.Time{}
	unclear := []LegacyConflict{{Target: Target{GearTarget, "bike"}, Record: LegacyReference{"chain_rotation_members", "mb"}, Code: "rotation_membership_unresolved"}}
	rotation := func(j *journal, data string) {
		j.add("rotation", "bike", day(21), "", `{"rotation":`+data+`}`)
		j.ops[len(j.ops)-1].Target.Kind = GearTarget
	}
	for _, tc := range []struct {
		name     string
		evidence LegacyEvidence
		points   []LegacyConflict
		members  []string
		entries  func(*journal)
		before   string
		after    string
	}{
		{"which is mounted", both, nil, []string{"a", "b"}, func(j *journal) { swap(j, 20, "b", "a") }, "rotation_conflict:bike rotation_conflict:bike", ""},
		{"earlier mounting", wrapped, nil, []string{"a", "b"}, func(j *journal) { swap(j, 1, "b", "") }, "rotation_history_incomplete:bike", ""},
		{"earlier mounting with a gap", wrapped, nil, []string{"a", "b"}, func(j *journal) { swap(j, 2, "b", "") }, "rotation_history_incomplete:bike", "rotation_history_incomplete:bike"},
		{"emptied in between", wrapped, nil, []string{"a", "b"}, func(j *journal) { swap(j, 1, "b", ""); swap(j, 3, "", "b") }, "rotation_history_incomplete:bike", ""},
		{"position without a rotation", wrapped, nil, nil, func(j *journal) { swap(j, 1, "b", "") }, "rotation_history_incomplete:bike", ""},
		{"joined another rotation", LegacyEvidence{Items: both.Items, Members: wrapped.Members}, unclear, []string{"a"}, func(j *journal) {
			rotation(j, `{"kind":"create","group":{"position":"other","memberIds":["b"]}}`)
		}, "rotation_membership_unresolved:bike", ""},
		{"joined its rotation", LegacyEvidence{Items: both.Items, Members: wrapped.Members}, unclear, []string{"a"}, func(j *journal) {
			rotation(j, `{"kind":"set","group":{"id":"g","legacy":true,"position":"chain","memberIds":["a","b"]}}`)
		}, "rotation_membership_unresolved:bike", ""},
		{"left as it is", wrapped, unclear, []string{"a"}, func(j *journal) {
			rotation(j, `{"kind":"dismiss","point":{"kind":"chain_rotation_groups","id":"g","code":"rotation_history_incomplete"}}`)
		}, "rotation_history_incomplete:bike rotation_membership_unresolved:bike", "rotation_membership_unresolved:bike"},
		{"one point of a rotation nobody took over", both, unclear, nil, func(j *journal) {
			rotation(j, `{"kind":"dismiss","point":{"kind":"chain_rotation_members","id":"mb","code":"rotation_membership_unresolved"}}`)
		}, "rotation_conflict:bike rotation_conflict:bike rotation_membership_unresolved:bike", "rotation_conflict:bike rotation_conflict:bike"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rotations *RotationBaseline
			if tc.members != nil {
				rotations = settled(tc.members...)
			}
			open := func(entries func(*journal)) string {
				return openPointsWith(t, tc.evidence, rotations, tc.points, nil, entries)
			}
			if got := open(nil); got != tc.before {
				t.Errorf("before %q, want %q", got, tc.before)
			}
			if got := open(tc.entries); got != tc.after {
				t.Errorf("after %q, want %q", got, tc.after)
			}
			if got := open(cancelled(tc.entries)); got != tc.before {
				t.Errorf("cancelled %q, want %q", got, tc.before)
			}
		})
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

// A point about a rotation names it with its members, so that the user can
// tell which one it is and set it up again.
func TestLegacyRotationPointDescribesItsGroup(t *testing.T) {
	e := LegacyEvidence{Rotations: []LegacyRotation{{ID: "g", GearID: "bike", Name: "Summer chains", IntervalKM: new(400.0)}, {ID: "h", GearID: "bike"}},
		Members: []LegacyMember{{ID: "mb", GroupID: "g", PartID: "b", Position: 2}, {ID: "ma", GroupID: "g", PartID: "a", Position: 1}}}
	review := Projection{Legacy: &Takeover{Evidence: e}}.NewLegacyReview(UsageIndex{}, nil)
	describe := func(kind, id, code string) LegacyConflict {
		return review.Described(LegacyConflict{Target: Target{GearTarget, "bike"}, Record: LegacyReference{kind, id}, Code: code})
	}
	got := describe("chain_rotation_members", "mb", "rotation_membership_unresolved")
	if got.Action != LegacyActionRotation || got.Rotation == nil || got.Rotation.ID != "g" || got.Rotation.Name != "Summer chains" ||
		!slices.Equal(got.Rotation.MemberIDs, []string{"a", "b"}) || got.Rotation.PartID != "b" || got.Rotation.Interval == nil || got.Rotation.Interval.Limit != 400000 {
		t.Errorf("member point %+v %+v", got, got.Rotation)
	}
	if got = describe("chain_rotation_groups", "h", "rotation_history_incomplete"); got.Action != LegacyActionOpen || got.Rotation == nil || got.Rotation.PartID != "" || got.Rotation.MemberIDs == nil {
		t.Errorf("group point %+v %+v", got, got.Rotation)
	}
	if got = describe("gear", "bike", "balance_conflict"); got.Rotation != nil {
		t.Errorf("other point %+v", got.Rotation)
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
