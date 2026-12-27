package sport

import (
	"slices"
	"testing"
)

func TestCompareRecordings(t *testing.T) {
	bike := Snapshot{Sport: "cycling"}
	mtb := Snapshot{Sport: "cycling", SubType: "mountain"}
	road := Snapshot{Sport: "cycling", SubType: "road"}
	run := Snapshot{Sport: "running"}
	indoor := Snapshot{Sport: "training", IsIndoor: true}
	tennis := Snapshot{Sport: "tennis"}
	electric := Snapshot{Sport: "cycling", IsElectric: true}
	ski := Snapshot{Sport: "alpine_skiing", SubType: "backcountry"}
	backcountry := Snapshot{Sport: "backcountry_skiing"}
	for _, tc := range []struct {
		name    string
		primary Snapshot
		others  []Snapshot
		want    Snapshot
		choices []Snapshot
	}{
		{"refinement", bike, []Snapshot{mtb}, mtb, nil},
		{"modifier", bike, []Snapshot{electric, {Sport: "cycling", IsVirtual: true}}, electric, nil},
		{"ambiguous refinement", bike, []Snapshot{road, mtb, road}, bike, []Snapshot{mtb, road, bike}},
		{"unique refinement", bike, []Snapshot{run, mtb}, mtb, []Snapshot{mtb, run, bike}},
		{"equivalent", ski, []Snapshot{backcountry, run}, ski, []Snapshot{ski, run}},
		{"equivalent reversed", backcountry, []Snapshot{ski}, backcountry, nil},
		{"indoor default", indoor, []Snapshot{tennis}, tennis, nil},
		{"unspecified", Snapshot{Sport: "unknown"}, []Snapshot{mtb, bike}, mtb, nil},
		{"nested refinement", bike, []Snapshot{mtb, {Sport: "cycling", SubType: "downhill"}}, Snapshot{Sport: "cycling", SubType: "downhill"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 2 {
				got := CompareRecordings(tc.primary, tc.others)
				if got.Sport != tc.want || !slices.Equal(got.Choices, tc.choices) {
					t.Fatalf("got %+v, want %+v and choices %+v", got, tc.want, tc.choices)
				}
				slices.Reverse(tc.others)
			}
		})
	}
}

func TestRefineRecording(t *testing.T) {
	previous := []Snapshot{{Sport: "hiking"}, {Sport: "walking"}}
	if previous[0].DisagreesWithAll(previous) || !(Snapshot{Sport: "running"}).DisagreesWithAll(previous) {
		t.Fatal("only a sport contradicting every kept sport should reopen the question")
	}
	source := Snapshot{Sport: "cycling", SubType: "mountain", IsElectric: true, IsVirtual: true}
	for _, s := range []Snapshot{{Sport: "cycling"}, {Sport: "running"}} {
		if source.RefinedBy(s) != source {
			t.Fatalf("lost recording details to %+v", s)
		}
	}
}
