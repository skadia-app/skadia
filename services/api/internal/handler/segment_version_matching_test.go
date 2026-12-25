package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// createOpen stores a course that goes east from the start of the rides.
func (s *lapTestServer) createOpen(t *testing.T, settings string) string {
	t.Helper()
	var segment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{"name":"Open course",`+settings+`,"allowed_predicates":`+cyclingOnly+
		`,"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"}`, http.StatusCreated), &segment); err != nil {
		t.Fatal(err)
	}
	return segment.ID
}

// A ride is evaluated with the direction the segment had on its day, however
// the segment is set today.
func TestMatchUsesDirectionOfVersion_DB(t *testing.T) {
	s := newLapTestServer(t)
	outAndBack := lapRide([][2]float64{{0, 0}, {400, 0}}, [][2]float64{{400, 0}, {0, 0}})
	now := time.Now()
	for _, tc := range []struct {
		name                  string
		first, second         bool
		wantBefore, wantAfter string
	}{
		{"both, then one", true, false, "[1 out 1 back]", "[2 out]"},
		{"one, then both", false, true, "[1 out]", "[2 out 2 back]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			segmentID := s.createOpen(t, fmt.Sprintf(`"segment_type":"standard","bidirectional":%t`, tc.first))
			s.newVersionFrom(t, segmentID, fmt.Sprintf(`"bidirectional":%t`, tc.second), now.AddDate(0, 0, -10))
			before, after := s.rideAt(t, outAndBack, now.AddDate(0, 0, -20)), s.rideAt(t, outAndBack, now.AddDate(0, 0, -1))
			expect := func(step string) {
				t.Helper()
				if gotBefore, gotAfter := s.directions(t, segmentID, before), s.directions(t, segmentID, after); gotBefore != tc.wantBefore || gotAfter != tc.wantAfter {
					t.Errorf("%s: rides %s and %s, want %s and %s", step, gotBefore, gotAfter, tc.wantBefore, tc.wantAfter)
				}
			}
			for _, ride := range []string{before, after} {
				if err := MatchActivitySegments(t.Context(), s.h.DB, ride, s.userID); err != nil {
					t.Fatal(err)
				}
			}
			expect("matched")
			s.recalculate(t, segmentID)
			expect("recalculated")
		})
	}
}
