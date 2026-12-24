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
	Segments       []routing.RouteSegment   `json:"segments"`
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

// assertWaysDescribeLine checks that the way details follow each other from the
// start of the line to its end.
func assertWaysDescribeLine(t *testing.T, variantID string, line suggestedLine) {
	t.Helper()
	var endIdx int
	for _, way := range line.Segments {
		startM := lineMeters(line.Coordinates[:way.FromIdx+1])
		if way.FromIdx != endIdx || math.Abs(way.FromDistM-startM) > 1+startM*0.01 {
			t.Fatalf("%s: way begins at point %d and %.0f m, want %d and %.0f m", variantID, way.FromIdx, way.FromDistM, endIdx, startM)
		}
		endIdx = way.ToIdx
	}
	if endIdx != len(line.Coordinates)-1 {
		t.Fatalf("%s: ways end at point %d of %d", variantID, endIdx, len(line.Coordinates)-1)
	}
}

func turnsBackAtFirstNode(line [][]float64) bool {
	var steps [][2]float64
	for i := 1; i < len(line) && len(steps) < 2; i++ {
		if metersBetween(line[i-1], line[i]) > 1 {
			steps = append(steps, [2]float64{line[i][0] - line[i-1][0], line[i][1] - line[i-1][1]})
		}
	}
	return len(steps) == 2 &&
		steps[0][0]*steps[1][0]+steps[0][1]*steps[1][1] < -0.99*math.Hypot(steps[0][0], steps[0][1])*math.Hypot(steps[1][0], steps[1][1])
}

// The start lies 278 m north of the way between two nodes, 432 m from the nearest one.
func TestSuggestRoutes_StartBesideWay_ApproachAtBothEnds(t *testing.T) {
	start := []float64{12.1045, 48.9925}
	for _, s := range suggestFrom(t, `{"start":[12.1045,48.9925],"target_distance_m":10000,"profile":"hiking"}`) {
		line := suggestedLineOf(t, s)
		first, last := line.Coordinates[0], line.Coordinates[len(line.Coordinates)-1]

		if len(line.ApproachFrom) < 2 || len(line.ApproachTo) < 2 {
			t.Fatalf("%s: approach has %d points at the start and %d at the end, want both",
				s.VariantID, len(line.ApproachFrom), len(line.ApproachTo))
		}
		ends := map[string][2][]float64{
			"approach begins at the start":     {line.ApproachFrom[0], start},
			"approach leads to the line":       {line.ApproachFrom[len(line.ApproachFrom)-1], first},
			"line leads to the last approach":  {last, line.ApproachTo[0]},
			"last approach ends at the start":  {line.ApproachTo[len(line.ApproachTo)-1], start},
			"line leaves and arrives together": {first, last},
		}
		for name, points := range ends {
			if m := metersBetween(points[0], points[1]); m > 1 {
				t.Errorf("%s: %s: %.0f m apart", s.VariantID, name, m)
			}
		}

		wholeM := lineMeters(line.ApproachFrom) + lineMeters(line.Coordinates) + lineMeters(line.ApproachTo)
		if math.Abs(line.TotalDistanceM-wholeM) > wholeM*0.01 {
			t.Errorf("%s: total %.0f m, line with approaches %.0f m", s.VariantID, line.TotalDistanceM, wholeM)
		}
		if math.Abs(s.TotalDistanceM-line.TotalDistanceM) > 1 {
			t.Errorf("%s: total %.0f m, in the line %.0f m", s.VariantID, s.TotalDistanceM, line.TotalDistanceM)
		}
		if math.Abs(s.DistanceM-lineMeters(line.Coordinates)) > wholeM*0.01 {
			t.Errorf("%s: distance %.0f m, line %.0f m", s.VariantID, s.DistanceM, lineMeters(line.Coordinates))
		}
		assertWaysDescribeLine(t, s.VariantID, line)
		if len(line.Profile) < 2 || math.Abs(line.Profile[len(line.Profile)-1].DistM-line.TotalDistanceM) > 1 {
			t.Fatalf("%s: profile does not end with the approach", s.VariantID)
		}
		for i := 1; i < len(line.Profile); i++ {
			if line.Profile[i].DistM < line.Profile[i-1].DistM {
				t.Fatalf("%s: profile goes back at %d", s.VariantID, i)
			}
		}
		// The nearest node lies in one direction. A route in the other must not visit it first.
		if turnsBackAtFirstNode(line.Coordinates) {
			t.Errorf("%s: route turns back at its first node", s.VariantID)
		}
	}
}

func TestSuggestRoutes_StartOnWay_NoApproach(t *testing.T) {
	for _, s := range suggestFrom(t, `{"start":[12.10,48.99],"target_distance_m":10000,"profile":"hiking"}`) {
		line := suggestedLineOf(t, s)
		if line.ApproachFrom != nil || line.ApproachTo != nil {
			t.Errorf("%s: unexpected approach", s.VariantID)
		}
		if math.Abs(line.TotalDistanceM-s.DistanceM) > s.DistanceM*0.01 {
			t.Errorf("%s: total %.0f m, distance %.0f m", s.VariantID, line.TotalDistanceM, s.DistanceM)
		}
	}
}

// The ways of one loop reach the target only together with the approach. Those
// of another reach it only without.
func TestSuggestRoutes_TargetIncludesTheApproach(t *testing.T) {
	for _, targetM := range []float64{6750, 10500} {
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

// The search selects loops by their length from the nearest node, but the user
// sees the length from the start on. The last loop is 7.3 km long in the search
// and 8.5 km in the list.
func TestSuggestRoutes_LabelsAndTargetFollowTheShownLength(t *testing.T) {
	const targetM = 7000.0
	suggestions := suggestFrom(t, `{"start":[12.109,48.9925],"target_distance_m":7000,"max_variants":3,"profile":"hiking"}`)
	want := []struct {
		label string
		via   []float64
	}{
		{"shortest", []float64{12.154, 48.99}},
		{"medium", []float64{12.154, 48.972}},
		{"longest", []float64{12.118, 48.963}},
	}
	if len(suggestions) != len(want) {
		t.Fatalf("%d suggestions, want %d", len(suggestions), len(want))
	}
	var beforeM float64
	for i, s := range suggestions {
		if s.VariantID != want[i].label || metersBetween(s.ViaPoint[:], want[i].via) > 1 {
			t.Errorf("suggestion %d is %s over %v, want %s over %v", i, s.VariantID, s.ViaPoint, want[i].label, want[i].via)
		}
		shownM := suggestedLineOf(t, s).TotalDistanceM
		if shownM < beforeM {
			t.Errorf("%s is %.0f m long, the one before it %.0f m", s.VariantID, shownM, beforeM)
		}
		if reached := math.Abs(shownM-targetM) <= 0.15*targetM; s.DistanceTargetAchieved != reached {
			t.Errorf("%s: target reached is %v at %.0f m", s.VariantID, s.DistanceTargetAchieved, shownM)
		}
		beforeM = shownM
	}
}

// The start lies between two nodes, 329 m from the nearest one.
func TestSuggestRoutes_StartBetweenTwoNodes(t *testing.T) {
	for name, start := range map[string][]float64{
		"on the way":                      {12.1045, 48.99},
		"beside the way without approach": {12.1045, 48.9908},
	} {
		t.Run(name, func(t *testing.T) {
			body := fmt.Sprintf(`{"start":[%f,%f],"target_distance_m":10000,"profile":"hiking"}`, start[0], start[1])
			for _, s := range suggestFrom(t, body) {
				line := suggestedLineOf(t, s)
				onWay := []float64{start[0], 48.99}
				first, last := line.Coordinates[0], line.Coordinates[len(line.Coordinates)-1]
				if metersBetween(first, onWay) > 1 || metersBetween(last, onWay) > 1 {
					t.Errorf("%s: line begins %.0f m and ends %.0f m from the start",
						s.VariantID, metersBetween(first, onWay), metersBetween(last, onWay))
				}
				lengthM := lineMeters(line.Coordinates)
				if math.Abs(line.TotalDistanceM-lengthM) > lengthM*0.01 || math.Abs(s.DistanceM-lengthM) > lengthM*0.01 {
					t.Errorf("%s: total %.0f m, distance %.0f m, line %.0f m", s.VariantID, line.TotalDistanceM, s.DistanceM, lengthM)
				}
				assertWaysDescribeLine(t, s.VariantID, line)
				if turnsBackAtFirstNode(line.Coordinates) {
					t.Errorf("%s: route turns back at its first node", s.VariantID)
				}
			}
		})
	}
}
