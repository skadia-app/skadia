package workshop

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBuildTimelineProjectsTireAcrossWheelMoves(t *testing.T) {
	jan := time.Date(2026, 1, 1, 0, 0, 0, 123, time.UTC)
	feb, mar, apr := jan.AddDate(0, 1, 0), jan.AddDate(0, 2, 0), jan.AddDate(0, 3, 0)
	changes := []Change{
		{ID: "transfer", At: apr, Moves: []Move{
			{PartID: "wheel", GearID: "other", Slot: "wheel_rear", Exclusive: true},
		}},
		{ID: "start", At: jan, Moves: []Move{
			{PartID: "a", GearID: "bike", Slot: "tire_front", Exclusive: true},
			{PartID: "b", GearID: "bike", Slot: "tire_rear", Exclusive: true},
		}},
		{ID: "nest", At: feb, Moves: []Move{
			{PartID: "a", ParentID: "wheel", Slot: "tire", Exclusive: true,
				Positions: map[string]string{"wheel_front": "tire_front", "wheel_rear": "tire_rear"}},
			{PartID: "wheel", GearID: "bike", Slot: "wheel_front", Exclusive: true},
		}},
		{ID: "reposition", At: mar, Moves: []Move{
			{PartID: "wheel", GearID: "bike", Slot: "wheel_rear", Exclusive: true},
			{PartID: "b"},
		}},
	}

	got, err := BuildTimeline(changes)
	if err != nil {
		t.Fatal(err)
	}
	if changes[0].ID != "transfer" {
		t.Fatal("replay reordered the input")
	}
	want := []Span{
		{PartID: "a", GearID: "bike", Position: "tire_front", Start: jan, End: mar},
		{PartID: "b", GearID: "bike", Position: "tire_rear", Start: jan, End: mar},
		{PartID: "wheel", GearID: "bike", Position: "wheel_front", Start: feb, End: mar},
		{PartID: "a", GearID: "bike", Position: "tire_rear", Start: mar, End: apr},
		{PartID: "wheel", GearID: "bike", Position: "wheel_rear", Start: mar, End: apr},
		{PartID: "a", GearID: "other", Position: "tire_rear", Start: apr},
		{PartID: "wheel", GearID: "other", Position: "wheel_rear", Start: apr},
	}
	if !slices.Equal(got.Effective, want) {
		t.Fatalf("effective spans = %+v, want %+v", got.Effective, want)
	}
	wantDirect := []DirectSpan{
		{PartID: "a", GearID: "bike", Slot: "tire_front", Start: jan, End: feb},
		{PartID: "a", ParentID: "wheel", Slot: "tire", Start: feb},
	}
	var direct []DirectSpan
	for _, span := range got.Direct {
		if span.PartID == "a" {
			direct = append(direct, span)
		}
	}
	if !slices.Equal(direct, wantDirect) {
		t.Fatalf("direct spans = %+v, want %+v", direct, wantDirect)
	}
}

func TestBuildTimelineAtomicWheelSwapAndReturn(t *testing.T) {
	jan := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	feb, apr := jan.AddDate(0, 1, 0), jan.AddDate(0, 3, 0)
	swap := func(at time.Time, from, to string) Change {
		return Change{ID: from + "-" + to, At: at, Moves: []Move{
			{PartID: to, GearID: "bike", Slot: "wheel_rear", Exclusive: true},
			{PartID: "cassette", ParentID: to, Slot: "cassette", Exclusive: true,
				Positions: map[string]string{"wheel_rear": "drivetrain"}},
			{PartID: from},
		}}
	}
	got, err := BuildTimeline([]Change{
		{ID: "start", At: jan, Moves: []Move{
			{PartID: "a", GearID: "bike", Slot: "wheel_rear", Exclusive: true},
			{PartID: "cassette", ParentID: "a", Slot: "cassette", Exclusive: true,
				Positions: map[string]string{"wheel_rear": "drivetrain"}},
		}},
		swap(apr, "b", "a"),
		swap(feb, "a", "b"),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []Span{
		{PartID: "a", GearID: "bike", Position: "wheel_rear", Start: jan, End: feb},
		{PartID: "cassette", GearID: "bike", Position: "drivetrain", Start: jan},
		{PartID: "b", GearID: "bike", Position: "wheel_rear", Start: feb, End: apr},
		{PartID: "a", GearID: "bike", Position: "wheel_rear", Start: apr},
	}
	if !slices.Equal(got.Effective, want) {
		t.Errorf("effective spans = %+v, want %+v", got.Effective, want)
	}
}

func TestBuildTimelineStoredAssemblyKeepsChildren(t *testing.T) {
	start := time.Unix(1, 0).UTC()
	store, back := start.Add(time.Hour), start.Add(2*time.Hour)
	root := Move{PartID: "a", GearID: "gear", Slot: "outer"}
	got, err := BuildTimeline([]Change{
		{ID: "start", At: start, Moves: []Move{
			{PartID: "f", ParentID: "e", Slot: "lining", Positions: map[string]string{"case": "inner"}},
			{PartID: "e", ParentID: "d", Slot: "box", Positions: map[string]string{"holder": "case"}},
			{PartID: "d", ParentID: "c", Slot: "holder"},
			{PartID: "c", ParentID: "b"},
			{PartID: "b", ParentID: "a"},
			root,
		}},
		{ID: "store", At: store, Moves: []Move{{PartID: "a"}}},
		{ID: "back", At: back, Moves: []Move{root}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Direct) != 7 || len(got.Effective) != 12 {
		t.Fatalf("unexpected assembly spans %+v", got)
	}
	for _, span := range got.Direct {
		if span.PartID != "a" && (span.Start != start || !span.End.IsZero()) {
			t.Errorf("child was removed in storage: %+v", span)
		}
	}
	for i, span := range got.Effective {
		if i < 6 && (span.Start != start || span.End != store) || i >= 6 && (span.Start != back || !span.End.IsZero()) {
			t.Errorf("unexpected effective boundaries: %+v", span)
		}
		if span.PartID == "f" && span.Position != "inner" {
			t.Errorf("lost nested projection: %+v", span)
		}
	}
}

func TestBuildTimelineOrdersChangesBeforeActivity(t *testing.T) {
	at := time.Unix(5, 987654321).UTC()
	got, err := BuildTimeline([]Change{
		{ID: "first-alphabetically", At: at, Order: 2, Moves: []Move{{PartID: "p", GearID: "b"}}},
		{ID: "last-alphabetically", At: at.In(time.FixedZone("east", 3600)), Order: 1, Moves: []Move{{PartID: "p", GearID: "a"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Direct, []DirectSpan{
		{PartID: "p", GearID: "a", Start: at, StartOrder: 1, End: at, EndOrder: 2},
		{PartID: "p", GearID: "b", Start: at, StartOrder: 2},
	}) {
		t.Errorf("lost an ordered mount: %+v", got.Direct)
	}
	if !slices.Equal(got.Effective, []Span{{PartID: "p", GearID: "b", Start: at}}) {
		t.Errorf("activity must only see the last mount: %+v", got.Effective)
	}
}

func TestBuildTimelineRejectsIntermediateConflict(t *testing.T) {
	at := time.Unix(20, 0)
	start := Change{ID: "start", At: at.Add(-time.Hour), Moves: []Move{
		{PartID: "tire", ParentID: "wheel", Slot: "tire", Exclusive: true, Positions: map[string]string{"front": "tire_front"}},
		{PartID: "valve", ParentID: "tire"},
		{PartID: "spare", GearID: "bike", Slot: "tire_front"},
	}}
	for _, tc := range []struct {
		name string
		move Move
		want string
	}{
		{"cycle", Move{PartID: "wheel", ParentID: "valve"}, "cycle"},
		{"local slot in storage", Move{PartID: "other", ParentID: "wheel", Slot: "tire"}, "tire"},
		{"projected slot", Move{PartID: "wheel", GearID: "bike", Slot: "front"}, "tire_front"},
		{"direct slot", Move{PartID: "other", GearID: "bike", Slot: "tire_front", Exclusive: true}, "tire_front"},
		{"unmapped position", Move{PartID: "wheel", GearID: "bike", Slot: "rear"}, "rear"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A slot is exclusive if either claimant requires it, in either traversal order.
			first := start
			first.Moves = slices.Clone(start.Moves)
			for i := range 2 {
				got, err := BuildTimeline([]Change{
					first,
					{ID: "remove", At: at, Order: 2, Moves: []Move{{PartID: tc.move.PartID}}},
					{ID: "backdate", At: at, Order: 1, Moves: []Move{tc.move}},
				})
				if err == nil || !strings.Contains(err.Error(), "backdate") || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("order %d: expected change and conflict details, got %v", i, err)
				}
				if len(got.Direct)+len(got.Effective) != 0 {
					t.Errorf("partial history returned: %+v", got)
				}
				slices.Reverse(first.Moves)
			}
		})
	}
}

func TestBuildTimelineAllowsFreeAndSharedSlots(t *testing.T) {
	got, err := BuildTimeline([]Change{{ID: "attach", At: time.Unix(1, 0), Moves: []Move{
		{PartID: "a", GearID: "g", Slot: "pair"},
		{PartID: "b", GearID: "g", Slot: "pair"},
		{PartID: "c", ParentID: "a", Slot: "insert", Exclusive: true},
		{PartID: "d", ParentID: "b", Slot: "insert", Exclusive: true},
		{PartID: "e", GearID: "a", Slot: "insert", Exclusive: true},
		{PartID: "f", GearID: "g"},
		{PartID: "h", GearID: "g"},
	}}})
	if err != nil || len(got.Effective) != 7 {
		t.Fatalf("unexpected shared or free slot conflict: %+v, %v", got, err)
	}
}

func TestBuildTimelineRejectsAmbiguousChanges(t *testing.T) {
	at := time.Unix(1, 0)
	for name, moves := range map[string][]Move{
		"missing part":              {{GearID: "g"}},
		"two targets":               {{PartID: "a", GearID: "g", ParentID: "b"}},
		"repeated part":             {{PartID: "a"}, {PartID: "a", GearID: "g"}},
		"detached slot":             {{PartID: "a", Slot: "s"}},
		"unnamed exclusive slot":    {{PartID: "a", GearID: "g", Exclusive: true}},
		"projection without parent": {{PartID: "a", GearID: "g", Positions: map[string]string{"s": "p"}}},
		"empty projection":          {{PartID: "a", ParentID: "b", Positions: map[string]string{"s": ""}}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := BuildTimeline([]Change{{ID: "bad", At: at, Moves: moves}}); err == nil {
				t.Fatal("expected invalid moves to fail")
			}
		})
	}
	for name, changes := range map[string][]Change{
		"missing ID":      {{At: at}},
		"missing time":    {{ID: "a"}},
		"duplicate ID":    {{ID: "a", At: at}, {ID: "a", At: at.Add(time.Hour)}},
		"duplicate order": {{ID: "a", At: at}, {ID: "b", At: at.UTC()}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := BuildTimeline(changes); err == nil {
				t.Fatal("expected invalid change to fail")
			}
		})
	}
}

func TestBuildTimelineSameMountCanChangeItsProjection(t *testing.T) {
	start, update := time.Unix(1, 0).UTC(), time.Unix(2, 0).UTC()
	got, err := BuildTimeline([]Change{
		{ID: "attach", At: start, Moves: []Move{
			{PartID: "wheel", GearID: "bike", Slot: "front"},
			{PartID: "tire", ParentID: "wheel", Slot: "tire"},
		}},
		{ID: "update", At: update, Moves: []Move{
			{PartID: "tire", ParentID: "wheel", Slot: "tire", Positions: map[string]string{"front": "tire_front"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Direct) != 2 || !slices.Equal(got.Effective, []Span{
		{PartID: "tire", GearID: "bike", Position: "tire", Start: start, End: update},
		{PartID: "wheel", GearID: "bike", Position: "front", Start: start},
		{PartID: "tire", GearID: "bike", Position: "tire_front", Start: update},
	}) {
		t.Errorf("projection update split the direct mount or lost the position change: %+v", got)
	}
}

func TestBuildTimelineStoredPartsWithoutMounts(t *testing.T) {
	got, err := BuildTimeline([]Change{{ID: "create", At: time.Unix(1, 0)}})
	if err != nil || len(got.Direct)+len(got.Effective) != 0 {
		t.Fatalf("inventory without mounts: %+v, %v", got, err)
	}
}
