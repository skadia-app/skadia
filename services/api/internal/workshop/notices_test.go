package workshop

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func noticeTask(id string, target Target, state DueState, minimum float64) TaskStatus {
	return TaskStatus{ID: id, Target: target, State: state, Conditions: []ConditionStatus{{
		Metric: DistanceM, Limit: 100, Minimum: minimum, State: state,
	}}}
}

func noticePage(t *testing.T, b NoticeBoard, q NoticeQuery) NoticePage {
	t.Helper()
	got, err := b.Page(q)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestNoticesDeduplicateAndKeepUnknownSeparate(t *testing.T) {
	gear := Target{GearTarget, "bike"}
	part := Target{PartTarget, "tire"}
	chain := Target{PartTarget, "chain"}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	due := noticeTask("direct", gear, Due, 100)
	due.Conditions = append(due.Conditions, due.Conditions[0])
	wear := MeasurementStatus{ID: "wear", Target: part, Latest: &MeasurementPoint{At: now}, Warning: true}
	input := NoticeSet{
		Locations:    map[Target]NoticeLocation{part: {GearID: gear.ID}, chain: {GearID: gear.ID}, gear: {Categories: []string{"cycling"}}},
		Tasks:        []TaskStatus{noticeTask("inspect", part, Overdue, 110), noticeTask("replace", part, DueSoon, 95), due, due},
		Measurements: []MeasurementStatus{wear, wear},
	}
	board, err := BuildNotices(input)
	if err != nil {
		t.Fatal(err)
	}
	p := noticePage(t, board, NoticeQuery{GearID: "bike", Limit: 1})
	if p.Counts.Open != 4 || p.Counts.Parts != 1 || p.Counts.Tasks != 3 || p.Counts.Measurements != 1 || p.Matches != 4 || len(p.Rows) != 1 || p.Rows[0].ID != "inspect" {
		t.Fatal(p)
	}
	if !board.MatchesTarget(part, FilterDue) || !board.MatchesTarget(part, FilterSoon) || board.WithoutInterval(part) {
		t.Fatal("target membership")
	}
	input.Tasks[0].State = Completed
	input.Tasks[2] = noticeTask("uncertain", gear, Unclear, 50)
	input.Tasks = input.Tasks[:3]
	input.Rotations = []RotationProgress{{ID: "rotate", Target: chain, Metric: DistanceM, Minimum: 500, Limit: 500}}
	board, err = BuildNotices(input)
	if err != nil {
		t.Fatal(err)
	}
	p = noticePage(t, board, NoticeQuery{})
	if p.Counts.Open != 3 || p.Counts.Unclear != 1 || p.Counts.Parts != 2 || p.Counts.Rotations != 1 || p.Matches != 3 || p.Rows[0].ID != "wear" || p.Rows[1].ID != "rotate" || p.Rows[2].ID != "replace" {
		t.Fatal(p)
	}
	for filter, id := range map[NoticeFilter]string{FilterSoon: "replace", FilterMeasurement: "wear", FilterUnclear: "uncertain"} {
		p = noticePage(t, board, NoticeQuery{Filter: filter})
		if p.Matches != 1 || p.Rows[0].ID != id || p.Counts.Open != 3 || p.Counts.Unclear != 1 {
			t.Fatalf("%s: %+v", filter, p)
		}
	}
	// A reached wear limit needs work now, just like a due task.
	if p = noticePage(t, board, NoticeQuery{Filter: FilterDue}); p.Matches != 2 || p.Counts.Due != 2 || p.Rows[0].ID != "wear" || p.Rows[1].ID != "rotate" {
		t.Fatalf("due: %+v", p)
	}
}

func TestNoticesFilterBeforePagingAndCurrentLocation(t *testing.T) {
	old := Target{GearTarget, "old"}
	current := Target{GearTarget, "new"}
	part := Target{PartTarget, "p"}
	free := Target{PartTarget, "free"}
	input := NoticeSet{Locations: map[Target]NoticeLocation{
		old: {Categories: []string{"a"}}, current: {Categories: []string{"b"}},
		part: {GearID: current.ID, Categories: []string{"a"}},
		free: {Categories: []string{"x", "y"}},
	}}
	for i := range 25 {
		input.Tasks = append(input.Tasks, noticeTask(fmt.Sprintf("t%02d", i), old, Overdue, float64(110+i)))
	}
	input.Tasks = append(input.Tasks, noticeTask("new", part, Due, 100), noticeTask("free", free, DueSoon, 90))
	board, err := BuildNotices(input)
	if err != nil {
		t.Fatal(err)
	}
	for category, id := range map[string]string{"b": "new", "x": "free", "y": "free"} {
		got := noticePage(t, board, NoticeQuery{Category: category, Limit: 1})
		if got.Counts.Open != 27 || got.Matches != 1 || got.Rows[0].ID != id {
			t.Fatal(got)
		}
	}
	got := noticePage(t, board, NoticeQuery{GearID: old.ID, Offset: 24, Limit: 2})
	if got.Counts.Open != 25 || got.Matches != 25 || len(got.Rows) != 1 || got.Rows[0].ID != "t00" {
		t.Fatal(got)
	}
	input.Locations[current] = NoticeLocation{Retired: true}
	input.Locations[free] = NoticeLocation{Stored: true}
	input.Rotations = []RotationProgress{{ID: "paused", Target: free, Metric: MovingTimeS, Limit: 10, Minimum: 11}}
	board, err = BuildNotices(input)
	if err != nil {
		t.Fatal(err)
	}
	got = noticePage(t, board, NoticeQuery{Offset: 200})
	if got.Counts.Open != 26 || got.Counts.Rotations != 0 || len(got.Rows) != 0 {
		t.Fatal(got)
	}
}

func TestNoticePriorityDatesAndMeasurementOrder(t *testing.T) {
	part := Target{PartTarget, "p"}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	wear := func(id string, at time.Time) MeasurementStatus {
		return MeasurementStatus{
			ID: id, Target: part, Warning: true, Latest: &MeasurementPoint{At: at},
		}
	}
	dated := func(id string, at time.Time) TaskStatus {
		return TaskStatus{ID: id, Target: part, State: Overdue, Primary: -1, OneOff: true, DueAt: at}
	}
	input := NoticeSet{
		Tasks:        []TaskStatus{dated("d1", now.Add(-time.Hour)), dated("d2", now.Add(-24*time.Hour))},
		Measurements: []MeasurementStatus{wear("a", now.Add(-time.Hour)), wear("c", now), wear("b", now)},
	}
	b, err := BuildNotices(input)
	if err != nil || !b.WithoutInterval(part) {
		t.Fatal(err)
	}
	got := noticePage(t, b, NoticeQuery{})
	for i, id := range []string{"d2", "d1", "b", "c", "a"} {
		if got.Rows[i].ID != id {
			t.Fatal(got)
		}
	}
	input.Tasks = append(input.Tasks, noticeTask("interval", part, Overdue, 101))
	b, err = BuildNotices(input)
	if err != nil || b.WithoutInterval(part) || noticePage(t, b, NoticeQuery{}).Rows[0].ID != "interval" {
		t.Fatal(err)
	}
}

func TestNoticeNextByShareThenDateAndRotationGaps(t *testing.T) {
	part := Target{PartTarget, "p"}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	input := NoticeSet{
		Locations: map[Target]NoticeLocation{part: {GearID: "bike"}},
		Tasks:     []TaskStatus{noticeTask("a", part, Current, 42), noticeTask("b", part, Current, 10)},
		Forecasts: []TaskForecast{{TaskID: "b", DueAt: now.Add(time.Hour), Estimated: true}},
	}
	board, err := BuildNotices(input)
	if err != nil {
		t.Fatal(err)
	}
	got := noticePage(t, board, NoticeQuery{})
	if got.Matches != 0 || got.First == nil || got.First.ID != "a" {
		t.Fatal(got)
	}
	// At the same share the known date comes first.
	input.Tasks[1] = noticeTask("b", part, Current, 42)
	board, err = BuildNotices(input)
	if err != nil {
		t.Fatal(err)
	}
	if got = noticePage(t, board, NoticeQuery{}); got.First == nil || got.First.ID != "b" || !got.First.Estimated {
		t.Fatal(got)
	}
	input.Rotations = []RotationProgress{{ID: "r", Target: part, Metric: DistanceM, Minimum: 40, Limit: 50}}
	board, err = BuildNotices(input)
	if err != nil {
		t.Fatal(err)
	}
	got = noticePage(t, board, NoticeQuery{})
	if got.Counts.Open != 0 || got.Counts.Unclear != 1 || got.First == nil || got.First.ID != "r" {
		t.Fatal(got)
	}
}

func TestNoticeRejectsInvalidSourceState(t *testing.T) {
	part := Target{PartTarget, "p"}
	task := noticeTask("inspect", part, WearLimit, 100)
	if _, err := BuildNotices(NoticeSet{Tasks: []TaskStatus{task}}); err == nil {
		t.Fatal("task with measurement status accepted")
	}
	rotation := RotationProgress{ID: "r", Target: part, Metric: Uses, Minimum: 10, Limit: 100}
	if _, err := BuildNotices(NoticeSet{Rotations: []RotationProgress{rotation}}); err == nil {
		t.Fatal("rotation with unsupported metric accepted")
	}
}

// Every list filter has a count of the same notices it lists, rotations and
// measurements included, independent of the filter and page requested.
func TestNoticeCountsPerFilter(t *testing.T) {
	gear := Target{GearTarget, "bike"}
	tire, chain := Target{PartTarget, "tire"}, Target{PartTarget, "chain"}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	input := NoticeSet{
		Locations: map[Target]NoticeLocation{tire: {GearID: gear.ID}, chain: {GearID: gear.ID}, gear: {}},
		Tasks: []TaskStatus{
			noticeTask("overdue", tire, Overdue, 120), noticeTask("due", gear, Due, 100),
			noticeTask("soon", tire, DueSoon, 95), noticeTask("plan", gear, Current, 10),
			noticeTask("unclear", gear, Unclear, 0), noticeTask("done", gear, Completed, 0),
		},
		Measurements: []MeasurementStatus{{ID: "wear", Target: tire, Latest: &MeasurementPoint{At: now}, Warning: true}},
		Rotations:    []RotationProgress{{ID: "rotate", Target: chain, Metric: DistanceM, Minimum: 500, Limit: 500}},
	}
	board, err := BuildNotices(input)
	if err != nil {
		t.Fatal(err)
	}
	want := NoticeCounts{Open: 5, Tasks: 3, Measurements: 1, Rotations: 1, Parts: 2, Unclear: 1, All: 7, Due: 4, DueSoon: 1, Current: 1}
	for _, filter := range []NoticeFilter{FilterAll, FilterOpen, FilterDue, FilterSoon, FilterMeasurement, FilterUnclear} {
		p := noticePage(t, board, NoticeQuery{Filter: filter, Limit: 1})
		if p.Counts != want {
			t.Fatalf("%s: counts %+v, want %+v", filter, p.Counts, want)
		}
		count := map[NoticeFilter]int{FilterAll: want.All, FilterOpen: want.Open, FilterDue: want.Due, FilterSoon: want.DueSoon, FilterMeasurement: want.Measurements, FilterUnclear: want.Unclear}[filter]
		if p.Matches != count {
			t.Fatalf("%s: %d matches, count %d", filter, p.Matches, count)
		}
	}
	if p := noticePage(t, board, NoticeQuery{Target: &chain}); p.Counts.All != 1 || p.Counts.Due != 1 || p.Counts.Rotations != 1 {
		t.Fatalf("chain: %+v", p.Counts)
	}
}

// A rotation in plan is part of the plan like a task in plan: "all" lists
// it, the open notices and the open count leave it out.
func TestNoticeListsRotationInPlanUnderAll(t *testing.T) {
	gear := Target{GearTarget, "bike"}
	chain := Target{PartTarget, "chain"}
	input := NoticeSet{
		Locations: map[Target]NoticeLocation{chain: {GearID: gear.ID}, gear: {}},
		Tasks:     []TaskStatus{noticeTask("plan", gear, Current, 10)},
		Rotations: []RotationProgress{{ID: "rotate", Target: chain, Metric: DistanceM, Minimum: 0, Limit: 400000, Complete: true}},
	}
	board, err := BuildNotices(input)
	if err != nil {
		t.Fatal(err)
	}
	all := noticePage(t, board, NoticeQuery{Filter: FilterAll})
	if all.Matches != 2 || all.Counts.All != 2 || all.Counts.Current != 2 || all.Counts.Open != 0 || all.Counts.Rotations != 0 {
		t.Fatalf("all: %+v", all)
	}
	var rotation *Notice
	for i := range all.Rows {
		if all.Rows[i].ID == "rotate" {
			rotation = &all.Rows[i]
		}
	}
	if rotation == nil || rotation.Kind != RotationNotice || rotation.State != Current || rotation.GearID != gear.ID {
		t.Fatalf("rotation row: %+v", all.Rows)
	}
	if open := noticePage(t, board, NoticeQuery{}); open.Matches != 0 {
		t.Fatalf("open: %+v", open)
	}
	if !board.MatchesTarget(chain, FilterAll) || board.MatchesTarget(chain, FilterOpen) {
		t.Fatal("target membership")
	}
}

// A reminder from before the takeover stays open next to certain ones, and
// stock never pushes equipment in use down the list.
func TestNoticesKeepReportedRemindersOpenAndStockLast(t *testing.T) {
	gear := Target{GearTarget, "bike"}
	spare, chain := Target{PartTarget, "spare"}, Target{PartTarget, "chain"}
	reported := noticeTask("reported", chain, Unclear, 0)
	reported.Reported = Overdue
	board, err := BuildNotices(NoticeSet{
		Locations: map[Target]NoticeLocation{chain: {GearID: gear.ID}, gear: {}, spare: {Stored: true}},
		Tasks: []TaskStatus{
			noticeTask("stock", spare, Overdue, 300), noticeTask("unclear", gear, Unclear, 0), reported, noticeTask("soon", gear, DueSoon, 95),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, n := range board.Ranked() {
		ids = append(ids, n.ID)
	}
	if !slices.Equal(ids, []string{"soon", "reported", "unclear", "stock"}) {
		t.Fatal(ids)
	}
	p := noticePage(t, board, NoticeQuery{Filter: FilterOpen})
	if p.Matches != 3 || p.Counts.Open != 3 || p.Counts.Stored != 1 || p.Counts.Unclear != 2 || p.Counts.Due != 1 || !p.Rows[2].Stored {
		t.Fatalf("%+v", p)
	}
}
