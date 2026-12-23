package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func (s *lapTestServer) preview(t *testing.T, activityID string, lat, lng float64, predicates string) lapPreview {
	t.Helper()
	body := fmt.Sprintf(`{"activity_id":%q,"lat":%f,"lng":%f,"allowed_predicates":%s}`, activityID, lat, lng, predicates)
	var preview lapPreview
	if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments/lap-preview", s.userID, body, http.StatusOK), &preview); err != nil {
		t.Fatal(err)
	}
	return preview
}

// The preview shows the laps that the activity then has, and later rides are timed as well.
func TestLapCourseFromActivity_DB(t *testing.T) {
	s := newLapTestServer(t)
	source := s.ride(t, lapRide(lapSquare400, lapSquare400))
	later := s.ride(t, lapRide([][2]float64{{0, 0}, {0, -300}, {0, 0}}, lapSquare400, lapSquare400, lapSquare400))
	detour := s.ride(t, lapRide(lapDetour150, lapDetour2000))

	preview := s.preview(t, source, 0.00002, 0.00002, cyclingOnly)
	if len(preview.Laps) != 2 || preview.Reason != "" {
		t.Fatalf("preview = %+v, want two laps", preview)
	}
	if preview.LengthM < 395 || preview.LengthM > 405 {
		t.Errorf("length = %.1f m, want about 400 m", preview.LengthM)
	}
	segmentID := s.create(t, source, preview.TrackGeoJSON)

	efforts := s.efforts(t, segmentID, source)
	if len(efforts) != len(preview.Laps) {
		t.Fatalf("efforts = %+v, want the %d laps of the preview", efforts, len(preview.Laps))
	}
	for i, l := range preview.Laps {
		if e := efforts[i]; !e.startedAt.Equal(l.StartedAt) || e.elapsedS != l.ElapsedTimeS || e.distanceM-l.DistanceM > 0.01 || l.DistanceM-e.distanceM > 0.01 {
			t.Errorf("lap %d: effort %+v, preview %v %ds %.1fm", i, e, l.StartedAt, l.ElapsedTimeS, l.DistanceM)
		}
		if l.ElapsedTimeS != 400 {
			t.Errorf("lap %d = %d s, want 400 s", i, l.ElapsedTimeS)
		}
	}
	if got := s.efforts(t, segmentID, later); len(got) != 3 {
		t.Errorf("later ride = %+v, want three laps", got)
	}
	if got := s.efforts(t, segmentID, detour); len(got) != 0 {
		t.Errorf("ride with detours past the finish = %+v, want none", got)
	}
	if _, _, meta, bidirectional := s.stored(t, segmentID); bidirectional || meta != `{"surface": "Asphalt"}` {
		t.Errorf("stored meta = %s, bidirectional = %v", meta, bidirectional)
	}
}

// Standing next to the finish leaves no trace in the line, the times and the distances.
func TestLapCourseFromActivityWithStops_DB(t *testing.T) {
	s := newLapTestServer(t)
	loop := lapRide(lapSquare400)
	var points [][2]float64
	for range 3 {
		points = append(points, loop[:3]...)
		for i := range 30 {
			points = append(points, [2]float64{loop[2][0] + float64(i%3)*0.00001, loop[2][1]})
		}
		points = append(points, loop[2:40]...)
	}
	ride := s.ride(t, append(points, loop[0]))

	preview := s.preview(t, ride, 0, 0, cyclingOnly)
	if len(preview.Laps) != 3 || preview.LengthM < 395 || preview.LengthM > 405 {
		t.Fatalf("preview = %d laps on %.1f m, want 3 on about 400 m", len(preview.Laps), preview.LengthM)
	}
	efforts := s.efforts(t, s.create(t, ride, preview.TrackGeoJSON), ride)
	if len(efforts) != 3 {
		t.Fatalf("efforts = %+v, want 3", efforts)
	}
	for i, l := range preview.Laps {
		if l.ElapsedTimeS < 390 || l.ElapsedTimeS > 410 || l.DistanceM < 395 || l.DistanceM > 405 || len(l.Coordinates) > 45 {
			t.Errorf("lap %d = %d s, %.1f m, %d points, want about 400 s, 400 m and 41 points", i, l.ElapsedTimeS, l.DistanceM, len(l.Coordinates))
		}
		if e := efforts[i]; e.elapsedS != l.ElapsedTimeS || e.distanceM-l.DistanceM > 0.01 || l.DistanceM-e.distanceM > 0.01 {
			t.Errorf("lap %d: effort %+v, preview %d s, %.1f m", i, e, l.ElapsedTimeS, l.DistanceM)
		}
	}
}

func TestPreviewLapCourseReasons_DB(t *testing.T) {
	s := newLapTestServer(t)
	const degreesPerM = 1 / 111_319.49
	shifted := func(points [][2]float64, eastM float64) [][2]float64 {
		moved := make([][2]float64, len(points))
		for i, p := range points {
			moved[i] = [2]float64{p[0], p[1] + eastM*degreesPerM}
		}
		return moved
	}
	// The first pass is at 0, the next one gapM to the east of it.
	spiral := func(gapM float64) [][2]float64 {
		points := [][2]float64{{0, 0}, {-0.002, 0}, {-0.002, 0.002}}
		return append(points, shifted([][2]float64{{0, 0}, {0.002, 0}, {0.004, 0}}, gapM)...)
	}
	twoLaps := lapRide(lapSquare400, lapSquare400)

	for name, tc := range map[string]struct {
		points     [][2]float64
		lng        float64
		predicates string
		wantLaps   int
		wantReason string
	}{
		"gap within the finish":   {spiral(29), 0, cyclingOnly, 1, ""},
		"gap beyond the finish":   {spiral(40), 20 * degreesPerM, cyclingOnly, 0, lapReasonNotClosed},
		"one pass":                {lapRide([][2]float64{{0, 0}, {500, 0}}), 0, cyclingOnly, 0, lapReasonNoSecondPass},
		"finish beside the ride":  {twoLaps, -0.01, cyclingOnly, 0, lapReasonNoSecondPass},
		"course under 150 m":      {lapRide(lapRect(40, 30), lapRect(40, 30)), 0, cyclingOnly, 0, lapReasonTooShort},
		"four points":             {[][2]float64{{0, 0}, {0.001, 0}, {0.001, 0.001}, {0, 0}}, 0, cyclingOnly, 0, lapReasonTooShort},
		"sport not selected":      {twoLaps, 0, `[{"sport":"running"}]`, 0, lapReasonSportNotSelected},
		"every sport":             {twoLaps, 0, `null`, 2, ""},
		"no sport":                {twoLaps, 0, `[]`, 0, lapReasonSportNotSelected},
		"another point of a loop": {twoLaps, 50 * degreesPerM, cyclingOnly, 1, ""},
	} {
		t.Run(name, func(t *testing.T) {
			ride := s.ride(t, tc.points)
			preview := s.preview(t, ride, 0, tc.lng, tc.predicates)
			if len(preview.Laps) != tc.wantLaps || preview.Reason != tc.wantReason {
				t.Fatalf("preview = %d laps, reason %q, want %d, %q", len(preview.Laps), preview.Reason, tc.wantLaps, tc.wantReason)
			}
			if tc.wantLaps > 0 {
				if efforts := s.efforts(t, s.create(t, ride, preview.TrackGeoJSON), ride); len(efforts) != tc.wantLaps {
					t.Fatalf("stored laps = %+v, want %d", efforts, tc.wantLaps)
				}
			}
		})
	}

	skiing := s.ride(t, twoLaps)
	if _, err := s.pool.Exec(t.Context(), `UPDATE activities SET sport_type = 'cross_country_skiing' WHERE id = $1`, skiing); err != nil {
		t.Fatal(err)
	}
	if preview := s.preview(t, skiing, 0, 0, cyclingOnly); preview.Reason != lapReasonSportUnsupported {
		t.Errorf("skiing: reason %q, want %q", preview.Reason, lapReasonSportUnsupported)
	}

	other := insertTestUser(t, s.pool)
	path, ride := "/api/v1/segments/lap-preview", s.ride(t, twoLaps)
	s.request(t, http.MethodPost, path, other, `{"activity_id":"`+ride+`","lat":0,"lng":0}`, http.StatusNotFound)
	s.request(t, http.MethodPost, path, s.userID, `{"activity_id":"`+uuid.NewString()+`","lat":0,"lng":0}`, http.StatusNotFound)
	s.request(t, http.MethodPost, path, s.userID, `{"activity_id":"x","lat":0,"lng":0}`, http.StatusBadRequest)
	s.request(t, http.MethodPost, path, s.userID, `{"activity_id":"`+ride+`"}`, http.StatusBadRequest)
	s.request(t, http.MethodPost, path, s.userID, `{"activity_id":"`+ride+`","lat":91,"lng":0}`, http.StatusBadRequest)
	s.request(t, http.MethodPost, path, s.userID, `{"activity_id":"`+ride+`","lat":0,"lng":0,"allowed_predicates":[{"sport":"diving"}]}`, http.StatusUnprocessableEntity)
}
