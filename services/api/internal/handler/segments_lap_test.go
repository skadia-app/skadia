package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

const cyclingOnly = `[{"sport":"cycling"}]`

type lapTestServer struct {
	h      *Handler
	pool   *pgxpool.Pool
	userID string
	router chi.Router
}

func newLapTestServer(t *testing.T) *lapTestServer {
	t.Helper()
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/segments", h.CreateSegment)
	r.Post("/api/v1/segments/lap-preview", h.PreviewLapCourse)
	r.Put("/api/v1/segments/{id}", h.UpdateSegment)
	r.Patch("/api/v1/segments/{id}/versions/{version_id}/geometry", h.UpdateSegmentVersionGeometry)
	r.Post("/api/v1/segments/{id}/versions/revisions/{revision_id}/rollback", h.RollbackSegmentVersionRevision)
	shutdown.Shutdown(time.Millisecond) // the tests run the backfill themselves
	t.Cleanup(shutdown.Reset)
	userID := insertTestUser(t, pool)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = $1`, userID) })
	return &lapTestServer{h: h, pool: pool, userID: userID, router: r}
}

// ride stores a cycling activity along the points, one every ten seconds.
func (s *lapTestServer) ride(t *testing.T, points [][2]float64) string {
	t.Helper()
	coordinates := make([]string, len(points))
	for i, p := range points {
		coordinates[i] = fmt.Sprintf("%.7f %.7f", p[1], p[0])
	}
	return insertActivityWithTrack(t, s.h.DB, s.userID, "cycling", "LINESTRING("+strings.Join(coordinates, ",")+")", points)
}

func (s *lapTestServer) request(t *testing.T, method, path, userID, body string, wantStatus int) []byte {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req.WithContext(withUserAndAdmin(req.Context(), userID, false)))
	if rec.Code != wantStatus {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, wantStatus, rec.Body.String())
	}
	return rec.Body.Bytes()
}

// create stores a lap course and times the stored rides.
func (s *lapTestServer) create(t *testing.T, activityID, track string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"name": "Example loop", "segment_type": "lap", "allowed_predicates": json.RawMessage(cyclingOnly),
		"bidirectional": true, "segment_type_meta": map[string]any{"surface": "Asphalt", "finish_lat": 1.5, "finish_lng": 2.5},
		"geojson_track": track, "source_activity_id": activityID,
	})
	if err != nil {
		t.Fatal(err)
	}
	var segment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, string(body), http.StatusCreated), &segment); err != nil {
		t.Fatal(err)
	}
	activity, err := s.h.DB.GetActivity(t.Context(), activityID)
	if err != nil {
		t.Fatal(err)
	}
	s.h.backfillSegmentEfforts(t.Context(), s.userID, segment.ID, activity)
	return segment.ID
}

type lapEffort struct {
	startedAt time.Time
	elapsedS  int
	distanceM float64
}

func (s *lapTestServer) efforts(t *testing.T, segmentID, activityID string) []lapEffort {
	t.Helper()
	rows, err := s.pool.Query(t.Context(), `
		SELECT started_at, elapsed_time_s, distance_m FROM segment_efforts
		WHERE segment_id = $1 AND activity_id = $2 AND superseded_at IS NULL
		ORDER BY started_at`, segmentID, activityID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var efforts []lapEffort
	for rows.Next() {
		var e lapEffort
		if err := rows.Scan(&e.startedAt, &e.elapsedS, &e.distanceM); err != nil {
			t.Fatal(err)
		}
		efforts = append(efforts, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return efforts
}

func (s *lapTestServer) stored(t *testing.T, segmentID string) (name, segmentType, meta string, bidirectional bool) {
	t.Helper()
	if err := s.pool.QueryRow(t.Context(), `SELECT name, segment_type, segment_type_meta::text, bidirectional FROM segments WHERE id = $1`, segmentID).
		Scan(&name, &segmentType, &meta, &bidirectional); err != nil {
		t.Fatal(err)
	}
	return name, segmentType, meta, bidirectional
}

// Neither an earlier version nor a route can turn a segment into a lap course.
func TestLapTypeChangeCode_DB(t *testing.T) {
	s := newLapTestServer(t)
	routes := routePublicationRouter(s.h)
	routeID := insertTestRoute(t, s.h, s.userID)
	publish := func(snapshotID, more string) *httptest.ResponseRecorder {
		return performRoutePublicationRequest(t, routes, http.MethodPost, "/api/v1/routes/"+routeID+"/publish-course", `{
			"route_snapshot_id":"`+snapshotID+`","source_route_version":1,"equivalence_decision":"version_specific","visibility":"private",`+more+`}`, s.userID)
	}
	first := publish(createRouteSnapshotViaHandler(t, routes, routeID, s.userID, "lap-type-first"),
		`"publish_policy":"new_course","compatibility_preset":"standard","operation_id":"lap-type-course"`)
	var course PublishRouteCourseResponse
	if err := json.Unmarshal(first.Body.Bytes(), &course); err != nil || first.Code != http.StatusCreated {
		t.Fatalf("publish = %d: %s", first.Code, first.Body.String())
	}
	asLap := publish(createRouteSnapshotViaHandler(t, routes, routeID, s.userID, "lap-type-second"),
		`"publish_policy":"new_version_same_course","compatibility_preset":"lap","operation_id":"lap-type-version",
		"target_publication_id":"`+course.PublicationID+`","target_course_segment_id":"`+course.CourseSegmentID+`",
		"target_course_segment_version_id":"`+course.CourseSegmentVersionID+`"`)

	from := time.Date(2025, 7, 1, 0, 0, 0, 0, time.UTC)
	revision, err := s.h.DB.UpdateSegmentVersionValidity(t.Context(), course.CourseSegmentID, course.CourseSegmentVersionID, s.userID, false,
		model.SegmentVersionValidityUpdate{OperationID: "lap-type-validity", ValidFromAt: &from, Recalculate: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(t.Context(), `
		UPDATE segment_version_revisions SET before_snapshot = jsonb_set(before_snapshot, '{segment,segment_type}', '"lap"') WHERE id = $1`, revision.ID); err != nil {
		t.Fatal(err)
	}
	rollback := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/segments/"+course.CourseSegmentID+"/versions/revisions/"+revision.ID+"/rollback", strings.NewReader(`{"reason":"undo"}`))
	s.router.ServeHTTP(rollback, req.WithContext(withUserAndAdmin(req.Context(), s.userID, false)))

	for name, rec := range map[string]*httptest.ResponseRecorder{"route": asLap, "rollback": rollback} {
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"segment_type_change_unsupported"`) {
			t.Errorf("%s = %d: %s", name, rec.Code, rec.Body.String())
		}
	}
}

func TestCreateLapCourseTooShort_DB(t *testing.T) {
	s := newLapTestServer(t)
	for name, tc := range map[string]struct {
		eastDeg, end string
		wantStatus   int
	}{
		"140 m":      {"0.00036", ",[0,0]", http.StatusUnprocessableEntity},
		"140 m open": {"0.00036", "", http.StatusUnprocessableEntity},
		"160 m":      {"0.00045", ",[0,0]", http.StatusCreated},
		"160 m open": {"0.00045", "", http.StatusCreated},
	} {
		body := `{"name":"Example loop","segment_type":"lap","allowed_predicates":` + cyclingOnly + `,"geojson_track":` +
			`"{\"type\":\"LineString\",\"coordinates\":[[0,0],[` + tc.eastDeg + `,0],[` + tc.eastDeg + `,0.00027],[0,0.00027]` + tc.end + `]}"}`
		if got := string(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, body, tc.wantStatus)); tc.wantStatus != http.StatusCreated && !strings.Contains(got, "at least 150 m") {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestUpdateLapCourseGeometry_DB(t *testing.T) {
	s := newLapTestServer(t)
	lapID := s.create(t, s.ride(t, lapRide(lapSquare400, lapSquare400)), `{"type":"LineString","coordinates":[[0,0],[0.0009,0],[0.0009,0.0009],[0,0.0009],[0,0]]}`)
	version := func() (id string, closed bool) {
		if err := s.pool.QueryRow(t.Context(), `
			SELECT id, ST_IsClosed(track) FROM segment_versions
			WHERE segment_id = $1 ORDER BY version_number DESC LIMIT 1`, lapID).Scan(&id, &closed); err != nil {
			t.Fatal(err)
		}
		return id, closed
	}
	first, _ := version()
	for _, tc := range []struct {
		name, coordinates string
		wantStatus        int
	}{
		{"short", "[[0,0],[0.00036,0],[0.00036,0.00027],[0,0.00027],[0,0]]", http.StatusUnprocessableEntity},
		{"ends far apart", "[[0,0],[0.0009,0],[0.0009,0.0009]]", http.StatusUnprocessableEntity},
		{"ends near each other", "[[0,0],[0.001,0],[0.001,0.001],[0,0.001],[0,0.0002]]", http.StatusOK},
	} {
		s.request(t, http.MethodPatch, "/api/v1/segments/"+lapID+"/versions/"+first+"/geometry", s.userID,
			`{"operation_id":"`+tc.name+`","reason":"test","track_geojson":{"type":"LineString","coordinates":`+tc.coordinates+`}}`, tc.wantStatus)
		if id, closed := version(); !closed || (id != first) != (tc.wantStatus == http.StatusOK) {
			t.Errorf("%s: new version %v, closed %v", tc.name, id != first, closed)
		}
	}
}

func TestUpdateLapCourse_DB(t *testing.T) {
	s := newLapTestServer(t)
	ride := s.ride(t, lapRide(lapSquare400, lapSquare400))
	lapID := s.create(t, ride, `{"type":"LineString","coordinates":[[0,0],[0.0009,0],[0.0009,0.0009],[0,0.0009],[0,0]]}`)
	if efforts := s.efforts(t, lapID, ride); len(efforts) != 2 || efforts[0].elapsedS != 400 {
		t.Fatalf("efforts = %+v, want two laps of 400 s", efforts)
	}
	standardID := insertTestSegment(t, s.pool, s.userID, TestSegmentOpts{})

	for _, tc := range []struct{ id, body string }{
		{lapID, `{"segment_type":"standard"}`},
		{lapID, `{"segment_type":"standard","new_version":true}`},
		{standardID, `{"segment_type":"lap"}`},
		{standardID, `{"segment_type":"lap","new_version":true}`},
	} {
		var problem struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(s.request(t, http.MethodPut, "/api/v1/segments/"+tc.id, s.userID, tc.body, http.StatusUnprocessableEntity), &problem); err != nil {
			t.Fatal(err)
		}
		if problem.Code != "segment_type_change_unsupported" {
			t.Errorf("%s: code = %q", tc.body, problem.Code)
		}
	}

	// A lap course stored earlier can have values that lap courses no longer have.
	if _, err := s.pool.Exec(t.Context(), `
		UPDATE segments SET bidirectional = true, segment_type_meta = segment_type_meta || '{"finish_lat": 1.5}' WHERE id = $1`, lapID); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"name":"Renamed loop","segment_type":"lap"}`,
		`{"bidirectional":true,"segment_type_meta":{"surface":"Asphalt","finish_lat":3.5,"finish_lng":4.5}}`,
	} {
		s.request(t, http.MethodPut, "/api/v1/segments/"+lapID, s.userID, body, http.StatusOK)
		name, segmentType, meta, bidirectional := s.stored(t, lapID)
		if name != "Renamed loop" || segmentType != "lap" || meta != `{"surface": "Asphalt"}` || bidirectional {
			t.Fatalf("after %s: %q, %s, %s, bidirectional %v", body, name, segmentType, meta, bidirectional)
		}
	}
	s.request(t, http.MethodPut, "/api/v1/segments/"+lapID, s.userID,
		`{"new_version":true,"segment_type_meta":{"surface":"Naturweg","finish_lat":3.5}}`, http.StatusOK)
	if _, _, meta, _ := s.stored(t, lapID); meta != `{"surface": "Naturweg"}` {
		t.Fatalf("meta = %s", meta)
	}
}
