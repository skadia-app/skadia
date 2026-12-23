package handler

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing"
)

type suggestedLine struct {
	Coordinates    [][]float64
	ApproachFrom   [][]float64              `json:"approach_from"`
	ApproachTo     [][]float64              `json:"approach_to"`
	TotalDistanceM float64                  `json:"total_distance_m"`
	Profile        []routing.ElevationPoint `json:"elevation_profile"`
}

func suggestedLineOf(t *testing.T, s RouteSuggestion) suggestedLine {
	t.Helper()
	var collection struct {
		Features []struct {
			Geometry struct {
				Coordinates [][]float64 `json:"coordinates"`
			} `json:"geometry"`
			Properties suggestedLine `json:"properties"`
		} `json:"features"`
	}
	if err := json.Unmarshal(s.GeoJSON, &collection); err != nil || len(collection.Features) != 1 {
		t.Fatalf("decode suggested line: %v", err)
	}
	line := collection.Features[0].Properties
	line.Coordinates = collection.Features[0].Geometry.Coordinates
	return line
}

func lineMeters(line [][]float64) float64 {
	var m float64
	for i := 1; i < len(line); i++ {
		m += metersBetween(line[i-1], line[i])
	}
	return m
}

// The start lies 278 m north of the way.
func TestSuggestRoutes_StartBesideWay_EndsWithTheApproach(t *testing.T) {
	start := []float64{12.1045, 48.9925}
	for _, s := range suggestFrom(t, `{"start":[12.1045,48.9925],"target_distance_m":10000,"profile":"hiking"}`) {
		line := suggestedLineOf(t, s)
		if len(line.ApproachTo) < 2 {
			t.Fatalf("%s: approach has %d points", s.VariantID, len(line.ApproachTo))
		}
		last := line.Coordinates[len(line.Coordinates)-1]
		if m := metersBetween(last, line.ApproachTo[0]); m > 1 {
			t.Errorf("%s: line ends %.0f m from the approach", s.VariantID, m)
		}
		if m := metersBetween(line.ApproachTo[len(line.ApproachTo)-1], start); m > 1 {
			t.Errorf("%s: approach ends %.0f m from the start", s.VariantID, m)
		}

		lineM := lineMeters(line.Coordinates)
		wholeM := lineM + lineMeters(line.ApproachTo)
		if math.Abs(line.TotalDistanceM-wholeM) > wholeM*0.01 {
			t.Errorf("%s: total %.0f m, line with approach %.0f m", s.VariantID, line.TotalDistanceM, wholeM)
		}
		if math.Abs(s.DistanceM-lineM) > lineM*0.01 {
			t.Errorf("%s: distance %.0f m, line %.0f m", s.VariantID, s.DistanceM, lineM)
		}
		if len(line.Profile) < 2 || math.Abs(line.Profile[len(line.Profile)-1].DistM-line.TotalDistanceM) > 1 {
			t.Fatalf("%s: profile does not end with the approach", s.VariantID)
		}
		for i := 1; i < len(line.Profile); i++ {
			if line.Profile[i].DistM < line.Profile[i-1].DistM {
				t.Fatalf("%s: profile goes back at %d", s.VariantID, i)
			}
		}
	}
}

func TestSuggestRoutes_StartOnWay_NoApproach(t *testing.T) {
	for _, s := range suggestFrom(t, `{"start":[12.10,48.99],"target_distance_m":10000,"profile":"hiking"}`) {
		line := suggestedLineOf(t, s)
		if line.ApproachFrom != nil || line.ApproachTo != nil {
			t.Errorf("%s: unexpected approach", s.VariantID)
		}
		if math.Abs(line.TotalDistanceM-s.DistanceM) > 1 {
			t.Errorf("%s: total %.0f m, distance %.0f m", s.VariantID, line.TotalDistanceM, s.DistanceM)
		}
	}
}

// The ways of one loop reach the target only together with the approach. Those
// of another reach it only without.
func TestSuggestRoutes_TargetIncludesTheApproach(t *testing.T) {
	for _, targetM := range []float64{6750, 8500} {
		reaches := func(lengthM float64) bool { return math.Abs(lengthM-targetM) <= 0.15*targetM }
		var differ bool
		for _, s := range suggestFrom(t, fmt.Sprintf(`{"start":[12.1045,48.9925],"target_distance_m":%.0f,"profile":"hiking"}`, targetM)) {
			shownM := suggestedLineOf(t, s).TotalDistanceM
			differ = differ || reaches(shownM) != reaches(s.DistanceM)
			if s.DistanceTargetAchieved != reaches(shownM) {
				t.Errorf("%s: target %.0f m reached is %v at %.0f m", s.VariantID, targetM, s.DistanceTargetAchieved, shownM)
			}
		}
		if !differ {
			t.Errorf("target %.0f m: the approach makes no difference", targetM)
		}
	}
}
