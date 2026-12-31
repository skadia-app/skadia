package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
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

// A ride shows the difficulty of its version. Correcting the segment reaches
// only the version of today.
func TestEffortsShowDetailsOfVersion_DB(t *testing.T) {
	s := newLapTestServer(t)
	outAndBack := lapRide([][2]float64{{0, 0}, {400, 0}}, [][2]float64{{400, 0}, {0, 0}})
	now := time.Now()
	segmentID := s.createOpen(t, `"segment_type":"trail","bidirectional":true,"segment_type_meta":{"mtb_scale":"2"}`)
	s.newVersionFrom(t, segmentID, `"segment_type_meta":{"mtb_scale":"4"},"bidirectional":false`, now.AddDate(0, 0, -10))
	before, after := s.rideAt(t, outAndBack, now.AddDate(0, 0, -20)), s.rideAt(t, outAndBack, now.AddDate(0, 0, -1))
	s.recalculate(t, segmentID)
	details := func(activityID string) string {
		t.Helper()
		efforts, err := s.h.DB.GetActivitySegmentEfforts(t.Context(), s.userID, activityID)
		if err != nil {
			t.Fatal(err)
		}
		var details []string
		for _, effort := range efforts {
			details = append(details, string(*effort.SegmentTypeMeta))
		}
		return strings.Join(details, " ")
	}
	const old = `{"mtb_scale": "2"} {"mtb_scale": "2"}`
	if gotBefore, gotAfter := details(before), details(after); gotBefore != old || gotAfter != `{"mtb_scale": "4"}` {
		t.Errorf("rides show %s and %s", gotBefore, gotAfter)
	}
	s.request(t, http.MethodPut, "/api/v1/segments/"+segmentID, s.userID,
		withSegmentStateJSON(t, s.h, segmentID, s.userID, false, `{"segment_type_meta":{"mtb_scale":"5"},"version_change":{"kind":"correction"}}`), http.StatusOK)
	if gotBefore, gotAfter := details(before), details(after); gotBefore != old || gotAfter != `{"mtb_scale": "5"}` {
		t.Errorf("rides show %s and %s after the correction", gotBefore, gotAfter)
	}
}

// The version of today has the details, type and direction of the segment after
// every change.
func TestVersionOfTodayKeepsDetails_DB(t *testing.T) {
	s := newLapTestServer(t)
	expect := func(step, segmentID, want string) {
		t.Helper()
		var ofSegment *string
		var ofVersion string
		var sameRules bool
		if err := s.pool.QueryRow(t.Context(), `SELECT s.segment_type_meta::text, sv.segment_type_meta::text,
				s.segment_type = sv.eligibility_segment_type AND s.bidirectional = sv.eligibility_bidirectional
			FROM segments s JOIN segment_versions sv ON sv.segment_id = s.id WHERE sv.id = $1`,
			segmentCurrentVersionID(t, s.pool, segmentID)).Scan(&ofSegment, &ofVersion, &sameRules); err != nil {
			t.Fatal(err)
		}
		if ofVersion != want || ofSegment != nil && *ofSegment != want {
			t.Errorf("%s: version has %s, want %s", step, ofVersion, want)
		}
		if !sameRules {
			t.Errorf("%s: version and segment differ in type or direction", step)
		}
	}
	store := func(segmentID string, meta *string) {
		t.Helper()
		if _, err := s.pool.Exec(t.Context(), `UPDATE segments SET segment_type_meta = $2::jsonb WHERE id = $1`, segmentID, meta); err != nil {
			t.Fatal(err)
		}
	}

	trailID := s.createOpen(t, `"segment_type":"trail","bidirectional":false,"segment_type_meta":{"mtb_scale":"3"}`)
	expect("created", trailID, `{"mtb_scale": "3"}`)
	s.request(t, http.MethodPost, "/api/v1/segments/"+trailID+"/reverse", s.userID, reverseBody(t, s.h, trailID, s.userID), http.StatusOK)
	expect("reversed", trailID, `{"mtb_scale": "3"}`)

	lapID := s.create(t, s.ride(t, lapRide(lapSquare400, lapSquare400)), `{"type":"LineString","coordinates":[[0,0],[0.0009,0],[0.0009,0.0009],[0,0.0009],[0,0]]}`)
	store(lapID, new(`{"surface": "Asphalt", "finish_lat": 1.5, "finish_lng": 2.5}`))
	s.request(t, http.MethodPut, "/api/v1/segments/"+lapID, s.userID, `{"name":"Renamed"}`, http.StatusOK)
	expect("lap course with former details renamed", lapID, `{"surface": "Asphalt"}`)

	store(trailID, nil)
	s.request(t, http.MethodPut, "/api/v1/segments/"+trailID, s.userID, `{"name":"Renamed"}`, http.StatusOK)
	expect("renamed without details", trailID, `{}`)
	if published, _, err := s.h.DB.PublishSegmentAndSeedRecalculationRun(t.Context(), trailID, s.userID, false, uuid.NewString(), false, nil); err != nil || !published {
		t.Errorf("publish without details: %v, %v", published, err)
	}
	expect("published without details", trailID, `{}`)
}
