package enrichment

import (
	"reflect"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/enrichment/lifts"
)

func TestPlanStreamLiftMatchesPreservesModeDispatch(t *testing.T) {
	rides := []lifts.RideWithIndices{{Ride: lifts.LiftRide{
		StartedAt: time.Unix(0, 0).UTC(), EndedAt: time.Unix(120, 0).UTC(),
		DurationS: 120, AscentM: 100, DistanceM: 600, Confidence: "high",
	}}}
	candidates := []lifts.OSMLiftCandidate{
		{SegmentID: "segment-a", SegmentVersionID: "version-a", LengthM: 600, BearingDeg: 90},
		{SegmentID: "segment-b", SegmentVersionID: "version-b", LengthM: 600, BearingDeg: 90},
	}
	overlaps := []lifts.RideOSMOverlap{{RideIdx: 0, OSMIdx: 0, HausdorffM: 5, IntersectionLen: 600}}

	for _, tc := range []struct {
		name       string
		opts       lifts.LiftDetectionOpts
		rides      []lifts.RideWithIndices
		wantAction lifts.SnapAction
		wantOSM    int
		wantStage3 []lifts.Stage3PlanEntry
	}{
		{"both", lifts.LiftDetectionOpts{Heuristic: true, OSMSnap: true}, rides, lifts.SnapActionSnap, 0,
			[]lifts.Stage3PlanEntry{{OSMCandidateIdx: 1, IsLiftSegmentMatch: true, IsMethodAOnly: true}}},
		{"heuristic", lifts.LiftDetectionOpts{Heuristic: true}, rides, lifts.SnapActionPassthrough, -1, nil},
		{"osm", lifts.LiftDetectionOpts{OSMSnap: true}, nil, "", 0,
			[]lifts.Stage3PlanEntry{
				{OSMCandidateIdx: 0, IsLiftSegmentMatch: true, IsMethodAOnly: true},
				{OSMCandidateIdx: 1, IsLiftSegmentMatch: true, IsMethodAOnly: true},
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stage2, stage3 := planStreamLiftMatches(tc.opts, tc.rides, candidates, overlaps, nil)
			if !reflect.DeepEqual(stage3, tc.wantStage3) {
				t.Fatalf("stage3 = %+v, want %+v", stage3, tc.wantStage3)
			}
			if len(stage2) != len(tc.rides) {
				t.Fatalf("stage2 count = %d, want %d", len(stage2), len(tc.rides))
			}
			if len(stage2) == 1 {
				got := stage2[0]
				if got.Action != tc.wantAction || got.RideIdx != 0 || got.OSMCandidateIdx != tc.wantOSM {
					t.Fatalf("stage2 = %+v, want action %q and OSM index %d", got, tc.wantAction, tc.wantOSM)
				}
				if tc.wantAction == lifts.SnapActionSnap && (got.SegmentID != "segment-a" || got.SegmentVersionID != "version-a") {
					t.Fatalf("snap lost segment provenance: %+v", got)
				}
			}
		})
	}
}

func TestPlanStreamLiftMatchesPartialOverlapBlocksStage3(t *testing.T) {
	rides := []lifts.RideWithIndices{{Ride: lifts.LiftRide{DurationS: 120, DistanceM: 300}}}
	candidates := []lifts.OSMLiftCandidate{{LengthM: 600}, {LengthM: 600}}
	overlaps := []lifts.RideOSMOverlap{{RideIdx: 0, OSMIdx: 1, HausdorffM: 5, IntersectionLen: 300}}
	stage2, stage3 := planStreamLiftMatches(lifts.LiftDetectionOpts{Heuristic: true, OSMSnap: true}, rides, candidates, overlaps, nil)
	if len(stage2) != 1 || stage2[0].Action != lifts.SnapActionPassthrough || stage2[0].OSMCandidateIdx != 1 {
		t.Fatalf("partial overlap lost its OSM relation: %+v", stage2)
	}
	want := []lifts.Stage3PlanEntry{{OSMCandidateIdx: 0, IsLiftSegmentMatch: true, IsMethodAOnly: true}}
	if !reflect.DeepEqual(stage3, want) {
		t.Fatalf("stage3 = %+v, want %+v", stage3, want)
	}
}

func TestPrepareStreamLiftPlanWithoutOSMDoesNotUseDatabase(t *testing.T) {
	for _, heuristic := range []bool{false, true} {
		plan, err := prepareStreamLiftPlan(t.Context(), nil, "", "", nil, "alpine_skiing",
			lifts.LiftDetectionOpts{Heuristic: heuristic, OSMSnap: true}, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.rides) != 0 || len(plan.osmCandidates) != 0 || len(plan.stage2) != 0 || len(plan.stage3) != 0 {
			t.Fatalf("empty stream produced a nonempty plan: %+v", plan)
		}
	}
}
