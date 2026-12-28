package workshop

import (
	"slices"
	"testing"
	"time"
)

func TestBikeTimelineKeepsLocalClaimsAndChildProjections(t *testing.T) {
	start := time.Unix(1, 0).UTC()
	attach := Change{ID: "attach", At: start, Moves: []Move{
		{PartID: "bar", GearID: "bike", Slot: "bars"},
		{PartID: "lever", ParentID: "bar", Slot: "custom", BikePosition: BikeLeft, PositionReason: "mount",
			Exclusive: true, Positions: map[string]string{"bars": "lever-projection"}},
		{PartID: "child", ParentID: "lever", Slot: "local", Positions: map[string]string{"lever-projection": "child-projection"}},
	}}
	got, err := BuildTimeline([]Change{attach})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got.Effective, Span{PartID: "lever", GearID: "bike", Position: BikeLeft, Start: start}) ||
		!slices.Contains(got.Effective, Span{PartID: "child", GearID: "bike", Position: "child-projection", Start: start}) {
		t.Fatalf("effective positions: %+v", got.Effective)
	}
	for _, conflict := range []Move{
		{PartID: "other", ParentID: "bar", Slot: "custom", BikePosition: BikeRight},
		{PartID: "other", GearID: "bike", Slot: "lever-projection"},
	} {
		if _, err := BuildTimeline([]Change{attach, {ID: "conflict", At: start.Add(time.Hour), Moves: []Move{conflict}}}); err == nil {
			t.Errorf("lost local or projected claim against %+v", conflict)
		}
	}
}

func TestBikeTimelineAtOneInstant(t *testing.T) {
	start := time.Unix(10, 0).UTC()
	at := start.Add(time.Hour)
	for _, tc := range []struct {
		name, removal string
		want          int
	}{
		{"legacy", "", 1},
		{"explicit removal", "storage", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Move{PartID: "p", GearID: "bike", Slot: "unit"}
			if tc.removal != "" {
				m.BikePosition, m.PositionReason = BikeCrank, "mount"
			}
			got, err := BuildTimeline([]Change{
				{ID: "first", At: start, Moves: []Move{m}},
				{ID: "back", At: at, Order: 3, Moves: []Move{m}},
				{ID: "off", At: at, Order: 2, Moves: []Move{{PartID: "p", PositionReason: tc.removal}}},
			})
			if err != nil || len(got.Effective) != tc.want || len(got.Direct) != 2 || !got.Direct[1].MountedSince().Equal(at) {
				t.Fatalf("timeline: %+v, %v", got, err)
			}
			if tc.want == 2 && (!got.Effective[0].End.Equal(at) || !got.Effective[1].Start.Equal(at) ||
				got.ContinuesAt("p", at, true)) {
				t.Fatalf("explicit removal joined at takeover: %+v", got)
			}
		})
	}
}

func TestBikeTimelineOrderedClarificationAtMountStart(t *testing.T) {
	at := time.Unix(10, 0).UTC()
	got, err := BuildTimeline([]Change{
		{ID: "clarify", At: at, Order: 2, Moves: []Move{{PartID: "p", GearID: "bike", BikePosition: BikeLeft, PositionReason: "precision"}}},
		{ID: "start", At: at, Order: 1, Moves: []Move{{PartID: "p", GearID: "bike"}}},
	})
	if err != nil || len(got.Direct) != 2 || !got.Direct[1].ContinuesMount() || got.Direct[0].EndOrder != 2 ||
		!slices.Equal(got.Effective, []Span{{PartID: "p", GearID: "bike", Position: BikeLeft, Start: at}}) {
		t.Fatalf("timeline: %+v, %v", got, err)
	}
}
