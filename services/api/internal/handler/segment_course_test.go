package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func courseLine(points string) string { return `{"type":"LineString","coordinates":[` + points + `]}` }

func invalidSegmentCourses() map[string]string {
	return map[string]string{
		"coordinates":     courseLine("[2,91],[2,1]"),
		"too_few_points":  courseLine("[2,1],[2,1]"),
		"too_short":       courseLine("[2,1],[2,1.0001]"),
		"too_many_points": courseLine(strings.Repeat("[2,1],", 100000) + "[2,2]"),
	}
}

func checkCourseProblem(t *testing.T, body []byte, code, reason string) {
	t.Helper()
	var problem struct{ Code, Reason string }
	if err := json.Unmarshal(body, &problem); err != nil || problem.Code != code || problem.Reason != reason {
		t.Fatalf("want %s/%s, got %s: %v", code, reason, body, err)
	}
}

func TestSegmentCourseCreateValidation_DB(t *testing.T) {
	s := newLapTestServer(t)
	post := func(track string, status int) []byte {
		return s.request(t, http.MethodPost, "/api/v1/segments", s.userID, fmt.Sprintf(`{"name":"Sample","geojson_track":%q}`, track), status)
	}
	for reason, track := range invalidSegmentCourses() {
		checkCourseProblem(t, post(track, 422), "segment_course_invalid", reason)
	}
	for _, track := range []string{courseLine("[null,1],[2,1]"), courseLine("[1,1,null],[2,1]"), courseLine("[2,1],[181,1]"), "{}"} {
		checkCourseProblem(t, post(track, 422), "segment_course_invalid", "coordinates")
	}
	var saved struct {
		Distance float64 `json:"distance_m"`
	}
	if err := json.Unmarshal(post(courseLine("[179.999,1,1],[-179.999,1,2]"), 201), &saved); err != nil || saved.Distance < 220 || saved.Distance > 224 {
		t.Fatalf("distance %v: %v", saved, err)
	}
}
