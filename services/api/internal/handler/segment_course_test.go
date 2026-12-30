package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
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

const courseCorrection = `{"kind":"correction"}`

func courseServer(t *testing.T) *lapTestServer {
	s := newLapTestServer(t)
	s.mountVersionRemovalRoutes()
	s.router.Get("/api/v1/segments/{id}/course-activities", s.h.SegmentCourseActivities)
	s.router.Put("/api/v1/segments/{id}/course", s.h.UpdateSegmentCourse)
	return s
}

func (s *lapTestServer) createCourse(t *testing.T, visibility string) string {
	t.Helper()
	var seg model.Segment
	body := fmt.Sprintf(`{"name":"Sample course","visibility":%q,"segment_type":"trail","allowed_predicates":%s,"geojson_track":%q,"segment_type_meta":{"surface":"gravel"}}`, visibility, cyclingOnly, courseLine("[0.0009,0],[0.0027,0]"))
	if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, body, 201), &seg); err != nil {
		t.Fatal(err)
	}
	return seg.ID
}

func courseBody(state, line, answer string) string {
	if answer == "" {
		answer = "null"
	}
	return fmt.Sprintf(`{"geojson_track":%q,"state":%q,"version_change":%s}`, line, state, answer)
}

func (s *lapTestServer) saveCourse(t *testing.T, id, line, answer string) model.UpdatedSegment {
	t.Helper()
	var result model.UpdatedSegment
	body := courseBody(segmentStateForTest(t, s.h, id, s.userID), line, answer)
	raw := s.request(t, http.MethodPut, "/api/v1/segments/"+id+"/course", s.userID, body, 200)
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestSegmentCourseRequest_DB(t *testing.T) {
	s := courseServer(t)
	id := s.createCourse(t, "public")
	path := "/api/v1/segments/" + id + "/course"
	state := segmentStateForTest(t, s.h, id, s.userID)
	put := func(body string, status int) []byte {
		return s.request(t, http.MethodPut, path, s.userID, body, status)
	}
	put("{", 400)
	put("{}", 400)
	put(`{"state":"`+strings.Repeat("x", 16<<20)+`"}`, 413)
	for reason, line := range invalidSegmentCourses() {
		checkCourseProblem(t, put(courseBody(state, line, ""), 422), "segment_course_invalid", reason)
	}
	for _, answer := range []string{"", courseCorrection, changedSinceJSON(2, true)} {
		res := s.saveCourse(t, id, courseLine("[0.00090000001,0,3],[0.0027,0,5]"), answer)
		if res.RecalculationRunID != nil || res.State != state || res.CourseEditable == nil || !*res.CourseEditable {
			t.Fatalf("unchanged course: %+v", res)
		}
	}
	checkCourseProblem(t, put(courseBody(state, courseLine("[0.0027,0],[0.0009,0]"), ""), 422), "segment_course_invalid", "reversed")
	shorter := courseLine("[0.0009,0],[0.002,0]")
	var question segmentChangeKindProblem
	if err := json.Unmarshal(put(courseBody(state, shorter, ""), 409), &question); err != nil {
		t.Fatal(err)
	}
	if question.Code != "segment_change_kind_required" || question.State != state || question.Versions != 1 || question.ComparableDefault || len(question.Changed) != 1 {
		t.Fatalf("question %+v", question)
	}
	field := question.Changed[0]
	if field.Field != "course" || field.Concerns != "way" || field.Old.(float64) < 200 || field.New.(float64) > 123 {
		t.Fatalf("course change %+v", field)
	}
	for _, answer := range []string{`{"kind":"correction","note":"ignored"}`, `{"kind":"correction","valid_from_day":"2021-01-01"}`, changedSinceJSON(-2, false)} {
		put(courseBody(state, shorter, answer), 422)
	}
	if s.revisionCount(t, id) != 0 {
		t.Fatal("validation wrote a revision")
	}
	for _, line := range []string{shorter, courseLine("[0.0009,0],[0.0027,0],[0,0]"), courseLine("[1,1],[1.01,1],[1,1.01],[1,1]"), courseLine("[1.01,1],[1,1.01],[1,1],[1.01,1]")} {
		s.saveCourse(t, id, line, courseCorrection)
	}
	checkCourseProblem(t, put(courseBody(state, "invalid", ""), 409), "segment_changed", "")
}

func TestSegmentCourseLegacyLines_DB(t *testing.T) {
	s := courseServer(t)
	id := s.createCourse(t, "private")
	path := "/api/v1/segments/" + id + "/course"
	// A short existing course is still a no-op, even with an answer.
	if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET track=ST_GeomFromText('LINESTRING(1 1,1 1.0001)',4326) WHERE segment_id=$1 AND validity_basis<>'rollback_retired'`, id); err != nil {
		t.Fatal(err)
	}
	for _, answer := range []string{"", courseCorrection} {
		if s.saveCourse(t, id, courseLine("[1,1],[1,1.0001]"), answer).RecalculationRunID != nil {
			t.Fatal("legacy no-op started a run")
		}
	}
	state := segmentStateForTest(t, s.h, id, s.userID)
	checkCourseProblem(t, s.request(t, http.MethodPut, path, s.userID, courseBody(state, courseLine("[1,1.0001],[1,1]"), ""), 422), "segment_course_invalid", "reversed")
	if _, err := s.pool.Exec(t.Context(), `UPDATE segment_versions SET track=ST_GeomFromText('LINESTRING(181 1,181 2)',4326) WHERE segment_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	result := s.saveCourse(t, id, courseLine("[181,1],[181,2]"), courseCorrection)
	if result.RecalculationRunID != nil || s.revisionCount(t, id) != 0 {
		t.Fatal("unchanged out-of-range course was modified")
	}
	checkCourseProblem(t, s.request(t, http.MethodPut, path, s.userID, courseBody(result.State, courseLine("[181,1],[181,3]"), ""), 422), "segment_course_invalid", "coordinates")
}

func TestSegmentCourseAccess_DB(t *testing.T) {
	s := courseServer(t)
	other := insertTestUser(t, s.pool)
	id := s.createCourse(t, "public")
	path := "/api/v1/segments/" + id
	for _, admin := range []bool{false, true} {
		raw := s.requestAs(t, http.MethodGet, path, other, admin, "", 200)
		if strings.Contains(string(raw), "course_editable") || strings.Contains(string(raw), "course_locked_reason") {
			t.Fatalf("non-owner edit fields %s", raw)
		}
		s.requestAs(t, http.MethodGet, path+"/course-activities", other, admin, "", 403)
		s.requestAs(t, http.MethodPut, path+"/course", other, admin, "{}", 403)
	}
	s.request(t, http.MethodGet, path+"/course-activities", "", "", 401)
	s.request(t, http.MethodPut, path+"/course", "", "{}", 401)
	scope := s.createScope(t, s.userID, []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &other, Permission: "view"}})
	s.request(t, http.MethodPut, path, s.userID, withSegmentStateJSON(t, s.h, id, s.userID, false,
		fmt.Sprintf(`{"visibility":"shared","access_scope_id":%q}`, scope.ID)), 200)
	s.request(t, http.MethodGet, path, other, "", 200)
	s.request(t, http.MethodGet, path+"/course-activities", other, "", 403)
	s.request(t, http.MethodPut, path+"/course", other, courseBody(segmentStateForTest(t, s.h, id, s.userID), courseLine("[1,1],[1,2]"), courseCorrection), 403)
	private := s.createCourse(t, "private")
	s.request(t, http.MethodGet, "/api/v1/segments/"+private+"/course-activities", other, "", 404)
	s.request(t, http.MethodPut, "/api/v1/segments/"+private+"/course", other, "{}", 404)
	for reason, query := range map[string]string{
		"map_lift":   `UPDATE segments SET segment_type='lift',osm_lift_id=12345678 WHERE id=$1`,
		"checkpoint": `UPDATE segments SET course_kind='checkpoint_sequence' WHERE id=$1`,
		"lap":        `UPDATE segments SET segment_type='lap' WHERE id=$1`,
		"read_only":  `UPDATE segment_versions SET valid_until_at=NOW()-interval '1 day' WHERE segment_id=$1`,
	} {
		id := s.createCourse(t, "private")
		if _, err := s.pool.Exec(t.Context(), query, id); err != nil {
			t.Fatal(err)
		}
		path := "/api/v1/segments/" + id
		var seg model.Segment
		if err := json.Unmarshal(s.request(t, http.MethodGet, path, s.userID, "", 200), &seg); err != nil || seg.CourseEditable == nil || *seg.CourseEditable || seg.CourseLockedReason != reason {
			t.Fatalf("%s: %+v, %v", reason, seg, err)
		}
		checkCourseProblem(t, s.request(t, http.MethodGet, path+"/course-activities", s.userID, "", 422), "segment_course_not_editable", reason)
		checkCourseProblem(t, s.request(t, http.MethodPut, path+"/course", s.userID, courseBody(seg.State, "invalid", ""), 422), "segment_course_not_editable", reason)
	}
	if _, err := s.pool.Exec(t.Context(), `UPDATE segments SET segment_type='lift' WHERE id=$1`, private); err != nil {
		t.Fatal(err)
	}
	s.request(t, http.MethodGet, "/api/v1/segments/"+private+"/course-activities", s.userID, "", 200)
	s.saveCourse(t, private, courseLine("[1,1],[1,2]"), courseCorrection)
}

func TestSegmentCourseCorrectionEfforts_DB(t *testing.T) {
	s := courseServer(t)
	id := s.createCourse(t, "public")
	rider := insertTestUser(t, s.pool)
	rides := []string{}
	for i, u := range []string{s.userID, rider} {
		rides = append(rides, s.rideForUserAt(t, u, "cycling", "public", lapRide([][2]float64{{0, 0}, {400, 0}}), time.Now().UTC().AddDate(-i-1, 0, 0)))
	}
	initial := s.fetchVersionsBody(t, id, s.userID, false)
	if _, _, err := s.h.DB.SeedSegmentRecalculationRun(t.Context(), s.userID, database.SegmentRecalculationScope{SegmentID: id, Audience: database.SegmentViewers, OperationID: uuid.NewString()}, "baseline", nil); err != nil {
		t.Fatal(err)
	}
	s.h.processSegmentRecalculationRuns(t.Context())
	for _, ride := range rides {
		if s.effortVersionNumber(t, id, ride) != 1 {
			t.Fatal("missing initial time")
		}
	}
	if _, err := s.pool.Exec(t.Context(), `UPDATE segments SET elevation_gain_m=22 WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	for i, line := range []string{courseLine("[0.0009,0],[0.0021,0]"), courseLine("[0.0009,0],[0.0027,0]")} {
		result := s.saveCourse(t, id, line, courseCorrection)
		if result.RecalculationRunID == nil || result.ElevationGainM != nil || result.DistanceM == nil || result.EffortCount != 0 || result.AthleteCount != 0 {
			t.Fatalf("before run: %+v", result)
		}
		periods := s.fetchVersionsBody(t, id, s.userID, false)
		if len(periods.Versions) != 1 || periods.Versions[0].ID == initial.Versions[0].ID || periods.Versions[0].ValidFromAt != nil || periods.Versions[0].LeaderboardGroupID != initial.Versions[0].LeaderboardGroupID {
			t.Fatalf("replacement %+v", periods)
		}
		for _, ride := range rides {
			if s.effortCountForActivity(t, id, ride) != 0 {
				t.Fatal("superseded time still active")
			}
		}
		var board []model.SegmentEffort
		readBoard := func() {
			if err := json.Unmarshal(s.request(t, http.MethodGet, "/api/v1/segments/"+id+"/leaderboard", s.userID, "", 200), &board); err != nil {
				t.Fatal(err)
			}
		}
		readBoard()
		if len(board) != 0 {
			t.Fatalf("board before run: %+v", board)
		}
		s.h.processSegmentRecalculationRuns(t.Context())
		for _, ride := range rides {
			if s.effortVersionNumber(t, id, ride) != i+2 {
				t.Fatal("missing replacement time")
			}
		}
		readBoard()
		if len(board) != 2 || board[0].RankOverall == nil || *board[0].RankOverall != 1 {
			t.Fatalf("board after run: %+v", board)
		}
	}
}

func TestSegmentCourseDatedResults_DB(t *testing.T) {
	for _, comparable := range []bool{true, false} {
		t.Run(fmt.Sprint(comparable), func(t *testing.T) {
			s := courseServer(t)
			id := s.createCourse(t, "public")
			path := "/api/v1/segments/" + id
			ride := lapRide([][2]float64{{0, 0}, {400, 0}})
			early := s.rideForUserAt(t, s.userID, "cycling", "public", ride, time.Now().UTC().AddDate(0, 0, -9))
			late := s.rideForUserAt(t, s.userID, "cycling", "public", ride, time.Now().UTC().AddDate(0, 0, -2))
			s.recalculate(t, id)
			if _, err := s.pool.Exec(t.Context(), `UPDATE segments SET elevation_gain_m=22 WHERE id=$1`, id); err != nil {
				t.Fatal(err)
			}
			result := s.saveCourse(t, id, courseLine("[0.0009,0],[0.0021,0]"), changedSinceJSON(5, comparable))
			if result.ElevationGainM != nil || result.DistanceM == nil || *result.DistanceM < 133 || *result.DistanceM > 134 {
				t.Fatalf("dated course: %+v", result)
			}
			s.h.processSegmentRecalculationRuns(t.Context())
			periods := s.fetchVersionsBody(t, id, s.userID, false)
			if len(periods.Versions) != 2 || (periods.Versions[0].LeaderboardGroupID == periods.Versions[1].LeaderboardGroupID) != comparable {
				t.Fatalf("leaderboard groups: %+v", periods)
			}
			for i, own := range []string{early, late} {
				var board []model.SegmentEffort
				url := path + "/leaderboard?only_mine=true&scope=version&version_id=" + periods.Versions[i].ID
				if err := json.Unmarshal(s.request(t, http.MethodGet, url, s.userID, "", 200), &board); err != nil {
					t.Fatal(err)
				}
				if comparable {
					if len(board) != 2 || board[0].ActivityID == board[1].ActivityID {
						t.Fatalf("shared leaderboard: %+v", board)
					}
				} else if len(board) != 1 || board[0].ActivityID != own {
					t.Fatalf("separate leaderboard: %+v", board)
				}
			}
			var trend struct {
				Performances []model.SegmentPerformance `json:"performances"`
			}
			if err := json.Unmarshal(s.request(t, http.MethodGet, path+"/performances", s.userID, "", 200), &trend); err != nil {
				t.Fatal(err)
			}
			p := trend.Performances
			if len(p) != 2 || p[0].ActivityID != late || !p[0].Comparable || p[1].ActivityID != early || p[1].Comparable != comparable {
				t.Fatalf("trend after dated change: %+v", p)
			}
		})
	}
}

func TestSegmentCourseDatedAndCorrection_DB(t *testing.T) {
	for _, comparable := range []bool{true, false} {
		t.Run(fmt.Sprint(comparable), func(t *testing.T) {
			s := courseServer(t)
			id := s.createCourse(t, "public")
			path := "/api/v1/segments/" + id
			ride := lapRide([][2]float64{{0, 0}, {400, 0}})
			early := s.rideAt(t, ride, time.Now().UTC().AddDate(0, 0, -12))
			late := s.rideAt(t, ride, time.Now().UTC().AddDate(0, 0, -2))
			s.recalculate(t, id)
			s.saveCourse(t, id, courseLine("[0.0009,0],[0.0024,0]"), changedSinceJSON(9, false))
			answer := strings.TrimSuffix(changedSinceJSON(5, comparable), "}") + `,"note":"A path"}`
			s.saveCourse(t, id, courseLine("[0.0009,0],[0.0021,0]"), answer)
			s.h.processSegmentRecalculationRuns(t.Context())
			if s.effortVersionNumber(t, id, early) != 1 || s.effortVersionNumber(t, id, late) != 3 {
				t.Fatal("wrong version for ride day")
			}
			before := s.fetchVersionsBody(t, id, s.userID, false)
			s.saveCourse(t, id, courseLine("[0.0009,0],[0.0023,0]"), courseCorrection)
			after := s.fetchVersionsBody(t, id, s.userID, false)
			if len(after.Versions) != 3 || s.effortCountForActivity(t, id, late) != 0 || s.effortVersionNumber(t, id, early) != 1 {
				t.Fatalf("before run: %+v", after)
			}
			old, next := before.Versions[2], after.Versions[2]
			if old.ID == next.ID || !old.ValidFromAt.Equal(*next.ValidFromAt) || old.LeaderboardGroupID != next.LeaderboardGroupID || next.ComparableWithPrevious != comparable || next.Note == nil || *next.Note != "A path" || next.Surface != "gravel" {
				t.Fatalf("old %+v, replacement %+v", old, next)
			}
			s.h.processSegmentRecalculationRuns(t.Context())
			if s.effortVersionNumber(t, id, late) != 4 {
				t.Fatal("missing corrected time")
			}
			s.request(t, http.MethodPost, path+"/reverse", s.userID, fmt.Sprintf(`{"state":%q}`, after.State), 200)
			reversed := s.fetchVersionsBody(t, id, s.userID, false)
			s.request(t, http.MethodDelete, path+"/versions/"+reversed.Versions[3].ID, s.userID, fmt.Sprintf(`{"state":%q}`, reversed.State), 200)
			if comparable {
				s.saveCourse(t, id, courseLine("[0.0009,0],[0.0025,0]"), courseCorrection)
				if s.fetchVersionsBody(t, id, s.userID, false).Versions[2].Reversed {
					t.Fatal("correction inherited retired direction")
				}
			}
			s.saveCourse(t, id, courseLine("[0.0009,0],[0.0026,0]"), changedSinceJSON(1, false))
			if s.fetchVersionsBody(t, id, s.userID, false).Versions[3].Reversed {
				t.Fatal("dated change inherited retired direction")
			}
			s.saveCourse(t, id, courseLine("[0.0009,0],[0.0022,0]"), courseCorrection)
			if s.fetchVersionsBody(t, id, s.userID, false).Versions[3].Reversed {
				t.Fatal("inherited retired direction")
			}
		})
	}
}

func TestSegmentCourseRemoval_DB(t *testing.T) {
	s := courseServer(t)
	id := s.createCourse(t, "public")
	ride := s.rideAt(t, lapRide([][2]float64{{0, 0}, {400, 0}}), time.Now().UTC().AddDate(0, 0, -1))
	s.recalculate(t, id)
	if s.effortVersionNumber(t, id, ride) != 1 {
		t.Fatal("missing initial time")
	}
	insertActivePrivacyZone(t, s.pool, s.userID, "POINT(7 47)", 100)
	path := "/api/v1/segments/" + id
	body := courseBody(segmentStateForTest(t, s.h, id, s.userID), courseLine("[7,47],[7.01,47.01]"), changedSinceJSON(3, false))
	s.request(t, http.MethodPut, path+"/course", s.userID, strings.TrimSuffix(body, "}")+`,"privacy_zone_confirmed":true}`, 200)
	s.h.processSegmentRecalculationRuns(t.Context())
	if s.effortCountForActivity(t, id, ride) != 0 {
		t.Fatal("unexpected time")
	}
	if _, err := s.pool.Exec(t.Context(), `UPDATE segments SET elevation_gain_m=33 WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	periods := s.fetchVersionsBody(t, id, s.userID, false)
	var restored model.UpdatedSegment
	raw := s.request(t, http.MethodDelete, path+"/versions/"+periods.Versions[1].ID, s.userID, fmt.Sprintf(`{"state":%q}`, periods.State), 200)
	if err := json.Unmarshal(raw, &restored); err != nil || restored.ElevationGainM != nil || restored.DistanceM == nil || *restored.DistanceM < 199 || *restored.DistanceM > 202 {
		t.Fatalf("restored: %s, %v", raw, err)
	}
	var count int
	if err := s.pool.QueryRow(t.Context(), `SELECT count(*) FROM segment_zone_confirmations WHERE segment_id=$1`, id).Scan(&count); err != nil || count != 0 {
		t.Fatalf("stale confirmation: %d %v", count, err)
	}
	s.h.processSegmentRecalculationRuns(t.Context())
	if s.effortVersionNumber(t, id, ride) != 1 {
		t.Fatal("missing recovered time")
	}
}

func TestSegmentCourseVersionGeometry_DB(t *testing.T) {
	s := courseServer(t)
	id := s.createCourse(t, "public")
	viewer := insertTestUser(t, s.pool)
	path := "/api/v1/segments/" + id + "/versions"
	s.saveCourse(t, id, courseLine("[0.0009,0],[0.005,0]"), changedSinceJSON(3, false))
	retired := s.fetchVersionsBody(t, id, s.userID, false).Versions[1].ID
	line := courseLine("[0.0009,0],[0.0021,0]")
	s.saveCourse(t, id, line, courseCorrection)
	for _, admin := range []bool{false, true} {
		var periods model.SegmentVersions
		user := s.userID
		if admin {
			user = viewer
		}
		metadata := s.requestAs(t, http.MethodGet, path, user, admin, "", 200)
		if err := json.Unmarshal(metadata, &periods); err != nil || len(periods.Versions) != 2 || strings.Contains(string(metadata), "track_geojson") ||
			periods.Versions[0].CourseDiffers == nil || !*periods.Versions[0].CourseDiffers ||
			periods.Versions[1].CourseDiffers == nil || *periods.Versions[1].CourseDiffers {
			t.Fatalf("comparison flags: %s (%v)", metadata, err)
		}
		raw := s.requestAs(t, http.MethodGet, path+"?include=geometry", user, admin, "", 200)
		if err := json.Unmarshal(raw, &periods); err != nil || len(periods.Versions) != 2 || strings.Contains(string(raw), retired) {
			t.Fatalf("periods: %s (%v)", raw, err)
		}
		v := periods.Versions[1]
		if v.TrackGeoJSON == nil || *v.TrackGeoJSON != line || v.DistanceM < 133 || v.DistanceM > 134 || periods.Versions[0].DistanceM < 200 {
			t.Fatalf("lines: %s", raw)
		}
	}
	public := s.fetchVersionsBody(t, id, viewer, false)
	if len(public.Versions) != 2 || public.Versions[0].CourseDiffers != nil || public.Versions[1].CourseDiffers != nil || public.Versions[1].TrackGeoJSON != nil || public.Versions[1].DistanceM < 133 || public.Versions[1].DistanceM > 134 {
		t.Fatalf("public: %+v", public)
	}
	// The same course in either direction needs no overlay.
	s.saveCourse(t, id, courseLine("[0.0009,0],[0.0027,0]"), courseCorrection)
	for _, reverse := range []bool{false, true} {
		if reverse {
			s.request(t, http.MethodPost, "/api/v1/segments/"+id+"/reverse", s.userID, fmt.Sprintf(`{"state":%q}`, segmentStateForTest(t, s.h, id, s.userID)), 200)
		}
		for _, v := range s.fetchVersionsBody(t, id, s.userID, false).Versions {
			if v.CourseDiffers == nil || *v.CourseDiffers {
				t.Fatalf("unexpected difference (reverse=%v): %+v", reverse, v)
			}
		}
	}
}
