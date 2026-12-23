package workshop

import (
	"slices"
	"testing"
	"time"
)

func TestLifecycleSuspendsForecastWithoutSplittingPhysicalMounts(t *testing.T) {
	gear := Target{GearTarget, "same"}
	part := Target{PartTarget, "same"}
	start := time.Unix(1, 123).UTC()
	at := func(day int) time.Time { return start.AddDate(0, 0, day) }
	timeline, err := BuildTimeline([]Change{
		{ID: "first", At: at(1), Moves: []Move{{PartID: "same", GearID: "same", Slot: "binding"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	changes := []StatusChange{
		{Target: gear, At: at(6), State: StatusActive},
		{Target: gear, At: at(0), State: StatusActive, Source: "takeover"},
		{Target: gear, At: at(2), State: StatusStored},
		{Target: gear, At: at(4), State: StatusActive},
		{Target: gear, At: at(5), State: StatusRetired},
		{Target: part, At: at(0), State: StatusNew},
	}
	life, err := BuildLifecycle(timeline, changes)
	if err != nil {
		t.Fatal(err)
	}
	if changes[0].At != at(6) || life.At(gear, at(1)).Source != "takeover" || life.At(gear, at(-1)).State != StatusUnknown {
		t.Fatalf("unexpected status origin: %+v", life)
	}
	for day, state := range []string{StatusActive, StatusActive, StatusStored, StatusStored, StatusActive, StatusRetired, StatusActive} {
		got := life.At(part, at(day))
		if day == 0 {
			if got.State != StatusNew || !got.Free || got.Active {
				t.Fatalf("before first mount: %+v", got)
			}
			continue
		}
		if got.State != StatusMounted || got.GearID != "same" || got.GearState != state || got.Free ||
			got.Active != (state == StatusActive) || got.Reminders != (state != StatusRetired) {
			t.Fatalf("day %d: %+v", day, got)
		}
	}
	expected := []ActiveSpan{
		{GearID: "same", Start: at(0), End: at(2)},
		{GearID: "same", Start: at(4), End: at(5)},
		{GearID: "same", Start: at(6)},
	}
	spans, err := eligibleSpans(UsageIndex{}.ActiveSpans(Projection{Lifecycle: life}), timeline.Effective)
	if err != nil {
		t.Fatal(err)
	}
	if got := spans[gear]; !slices.Equal(got, expected) {
		t.Fatalf("gear spans: %+v", got)
	}
	expected[0].Start = at(1)
	if got := spans[part]; !slices.Equal(got, expected) {
		t.Fatalf("part spans: %+v", got)
	}
	if len(timeline.Effective) != 1 || !timeline.Effective[0].End.IsZero() {
		t.Fatal("status split the mounting interval")
	}
}

func TestLifecycleOrderedStorageAndReactivation(t *testing.T) {
	at := time.Unix(10, 0).UTC()
	gear, wheel, child := Target{GearTarget, "bike"}, Target{PartTarget, "wheel"}, Target{PartTarget, "valve"}
	mount := Move{PartID: "wheel", GearID: "bike"}
	timeline, err := BuildTimeline([]Change{
		{ID: "start", At: at, Order: 1, Moves: []Move{mount, {PartID: "tire", ParentID: "wheel"}, {PartID: "valve", ParentID: "tire"}}},
		{ID: "store", At: at, Order: 2, Moves: []Move{{PartID: "wheel"}}},
		{ID: "mount", At: at, Order: 5, Moves: []Move{mount}},
	})
	if err != nil {
		t.Fatal(err)
	}
	life, err := BuildLifecycle(timeline, []StatusChange{
		{Target: gear, At: at, State: StatusActive},
		{Target: wheel, At: at, State: StatusNew},
		{Target: wheel, At: at, Order: 3, State: StatusRetired},
		{Target: wheel, At: at, Order: 4, State: StatusStored},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !life.AtOrder(child, at, 1).Active || !life.At(child, at).Active {
		t.Fatal("same-instant mounts unavailable")
	}
	if got := life.AtOrder(child, at, 2); got.State != StatusStored || got.Free || got.ParentID != "tire" || got.GearID != "" || !got.Reminders {
		t.Fatalf("child in storage: %+v", got)
	}
	if got := life.AtOrder(wheel, at, 2); got.State != StatusStored || !got.Free {
		t.Fatalf("removed assembly: %+v", got)
	}
	if life.AtOrder(child, at, 3).Reminders || life.AtOrder(wheel, at, 3).Free || !life.AtOrder(wheel, at, 4).Free {
		t.Fatal("retirement did not propagate")
	}
}

// The review asks for the end of a mounting and for the retirement one after
// the other, so either may be recorded first.
func TestLifecycleRetirementAtTheEndOfAMounting(t *testing.T) {
	start, end := time.Unix(1, 0).UTC(), time.Unix(9, 0).UTC()
	for _, removed := range []int64{2, 4} {
		timeline, err := BuildTimeline([]Change{
			{ID: "mount", At: start, Order: 1, Moves: []Move{{PartID: "p", GearID: "g"}}},
			{ID: "remove", At: end, Order: removed, Moves: []Move{{PartID: "p"}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		part := Target{PartTarget, "p"}
		life, err := BuildLifecycle(timeline, []StatusChange{{Target: part, At: end, Order: 3, State: StatusRetired}})
		if err != nil {
			t.Fatalf("removed at order %d: %v", removed, err)
		}
		if got := life.At(part, end); got.State != StatusRetired || got.Free {
			t.Fatalf("removed at order %d: %+v", removed, got)
		}
		if _, err = BuildLifecycle(timeline, []StatusChange{{Target: part, At: end.Add(-1), Order: 3, State: StatusRetired}}); err == nil {
			t.Fatal("mounted while retired")
		}
	}
}

func TestLifecycleRejectsConflictingPastStatus(t *testing.T) {
	at := time.Unix(1, 0).UTC()
	p := Target{PartTarget, "p"}
	gear := Target{GearTarget, "g"}
	timeline, err := BuildTimeline([]Change{
		{ID: "mount", At: at, Order: 2, Moves: []Move{{PartID: "p", GearID: "g"}}},
		{ID: "remove", At: at, Order: 4, Moves: []Move{{PartID: "p"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	consumed := StatusChange{Target: p, At: at, Order: 4, State: StatusConsumed}
	life, err := BuildLifecycle(timeline, []StatusChange{consumed})
	if err != nil {
		t.Fatal(err)
	}
	if got := life.At(p, at); got.State != StatusConsumed || got.Free || got.Reminders {
		t.Fatalf("consumed: %+v", got)
	}
	for name, events := range map[string][]StatusChange{
		"backdated consumption": {{Target: p, At: at, State: StatusConsumed}},
		"retired during mount":  {{Target: p, At: at, Order: 3, State: StatusRetired}, {Target: p, At: at, Order: 5, State: StatusStored}},
		"consumed reactivation": {consumed, {Target: p, At: at, Order: 5, State: StatusStored}},
		"new after mount":       {{Target: p, At: at, Order: 5, State: StatusNew}},
		"ambiguous":             {{Target: p, At: at, State: StatusNew}, {Target: p, At: at, State: StatusStored}},
		"no target":             {{At: at, State: StatusNew}},
		"no instant":            {{Target: p, State: StatusStored}},
		"invalid gear state":    {{Target: gear, At: at, State: StatusConsumed}},
		"derived state":         {{Target: p, At: at, State: StatusMounted}},
		"invalid part state":    {{Target: p, At: at, State: StatusActive}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := BuildLifecycle(timeline, events); err == nil {
				t.Fatal("invalid history accepted")
			}
		})
	}
}

func TestLifecycleAssignmentConflictsKeepEstablishedEvidence(t *testing.T) {
	gear := Target{GearTarget, "g"}
	at := time.Unix(10, 0).UTC()
	life, err := BuildLifecycle(Timeline{}, []StatusChange{
		{Target: gear, At: at, State: StatusActive},
		{Target: gear, At: at.Add(time.Hour), State: StatusStored},
		{Target: gear, At: at.Add(2 * time.Hour), State: StatusRetired},
		{Target: gear, At: at.Add(3 * time.Hour), State: StatusActive},
	})
	if err != nil {
		t.Fatal(err)
	}
	assignment := func(id string, offset int) Assignment {
		return Assignment{GearID: "g", ActivityID: id, StartedAt: at.Add(time.Duration(offset) * time.Hour)}
	}
	rows := []Assignment{assignment("a", -1), assignment("b", 0), assignment("c", 1), assignment("c", 1), assignment("d", 2), assignment("e", 3), assignment("f", 2)}
	rows[6].IsGroupSecondary = true
	checked, issues := life.CheckAssignments(rows)
	// The assignment before any recorded status is no contradiction.
	if len(issues) != 2 || issues[0].State != StatusStored || issues[1].State != StatusRetired ||
		rows[2].Provisional || checked[0].Provisional || checked[1].Provisional || !checked[2].Provisional ||
		!checked[3].Provisional || !checked[4].Provisional || checked[5].Provisional {
		t.Fatalf("checked=%+v issues=%+v", checked, issues)
	}
	uses, err := ResolveUsage(checked, nil)
	if err != nil || len(uses) != 5 || !uses[2].Provisional || uses[2].Reading(Uses).Value != 1 {
		t.Fatalf("usage=%+v, %v", uses, err)
	}
	if life.AssignmentState("other", at) != StatusUnknown || life.AssignmentState("g", at) != StatusActive {
		t.Fatal("assignment eligibility")
	}
}

func TestLifecycleDoesNotAddChildrenToUnavailableParent(t *testing.T) {
	at := time.Unix(1, 0).UTC()
	timeline, err := BuildTimeline([]Change{
		{ID: "attach", At: at, Order: 1, Moves: []Move{{PartID: "child", ParentID: "assembly"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []StatusChange{
		{Target: Target{PartTarget, "assembly"}, At: at, State: StatusRetired},
		{Target: Target{PartTarget, "assembly"}, At: at, Order: 2, State: StatusConsumed},
	} {
		if _, err := BuildLifecycle(timeline, []StatusChange{change}); err == nil {
			t.Fatalf("invalid parent: %+v", change)
		}
	}
}

func TestLifecycleActiveSpansRequireGearEvidenceOnTransfers(t *testing.T) {
	at := time.Unix(1, 0).UTC()
	first, move, end := at.Add(time.Hour), at.Add(2*time.Hour), at.Add(3*time.Hour)
	timeline, err := BuildTimeline([]Change{
		{ID: "install", At: at, Moves: []Move{{PartID: "p", GearID: "a"}}},
		{ID: "transfer", At: move, Moves: []Move{{PartID: "p", GearID: "b"}}},
		{ID: "detach", At: end, Moves: []Move{{PartID: "p"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	a, b, part := Target{GearTarget, "a"}, Target{GearTarget, "b"}, Target{PartTarget, "p"}
	life, err := BuildLifecycle(timeline, []StatusChange{
		{Target: a, At: first, State: StatusActive},
		{Target: a, At: move, State: StatusStored},
		{Target: b, At: at, State: StatusActive},
		{Target: b, At: move, State: StatusStored},
		{Target: b, At: move, Order: 1, State: StatusActive},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := life.At(part, at); got.State != StatusMounted || got.GearState != StatusUnknown || got.Active {
		t.Fatalf("unknown prehistory: %+v", got)
	}
	if got := life.AtOrder(part, move, 0); got.Active || got.GearState != StatusStored {
		t.Fatalf("before reactivation: %+v", got)
	}
	spans, err := eligibleSpans(UsageIndex{}.ActiveSpans(Projection{Lifecycle: life}), timeline.Effective)
	if err != nil {
		t.Fatal(err)
	}
	if got := spans[part]; !slices.Equal(got, []ActiveSpan{
		{GearID: "a", Start: first, End: move}, {GearID: "b", Start: move, End: end},
	}) {
		t.Fatalf("unexpected forecast periods: %+v", got)
	}
	if got := spans[b]; !slices.Equal(got, []ActiveSpan{{GearID: "b", Start: at}}) {
		t.Fatalf("split day without interruption: %+v", got)
	}
}

// Records that name a gear without proving the mount leave the part's place
// open: it is neither mounted nor a spare until the place is recorded.
func TestLifecycleUnprovenPlace(t *testing.T) {
	part := Target{PartTarget, "p"}
	at := func(day int) time.Time { return time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC) }
	unproven := StatusChange{Target: part, At: at(10), State: StatusUnknown, GearID: "bike"}
	build := func(changes []Change, statuses ...StatusChange) Lifecycle {
		t.Helper()
		timeline, err := BuildTimeline(changes)
		if err != nil {
			t.Fatal(err)
		}
		l, err := BuildLifecycle(timeline, append([]StatusChange{unproven}, statuses...))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	mount := func(from, to int) []Change {
		out := []Change{{ID: "on", At: at(from), Moves: []Move{{PartID: "p", GearID: "bike"}}}}
		if to > 0 {
			out = append(out, Change{ID: "off", At: at(to), Moves: []Move{{PartID: "p"}}})
		}
		return out
	}
	for name, tc := range map[string]struct {
		life     Lifecycle
		state    string
		presumed string
		free     bool
	}{
		"open":                 {build(nil), StatusUnknown, "bike", false},
		"earlier mount ended":  {build(mount(1, 5)), StatusUnknown, "bike", false},
		"mounted since before": {build(mount(1, 0)), StatusMounted, "", false},
		"removed afterwards":   {build(mount(1, 12)), StatusStored, "", true},
		"put into storage":     {build(nil, StatusChange{Target: part, At: at(12), State: StatusStored}), StatusStored, "", true},
	} {
		if a := tc.life.At(part, at(20)); a.State != tc.state || a.PresumedGearID != tc.presumed || a.Free != tc.free {
			t.Errorf("%s: %+v", name, a)
		}
	}
	unproven.GearID = ""
	if _, err := BuildLifecycle(Timeline{}, []StatusChange{unproven}); err == nil {
		t.Error("accepted an unknown place without a presumed gear")
	}
}
