package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// recalculate evaluates all rides of the user on the segment again.
func (s *lapTestServer) recalculate(t *testing.T, segmentID string) {
	t.Helper()
	if _, _, err := s.h.DB.SeedSegmentRecalculationRun(t.Context(), s.userID, database.SegmentRecalculationScope{
		SegmentID: segmentID, Audience: database.SegmentUser(s.userID), OperationID: uuid.NewString(),
	}, "test", nil); err != nil {
		t.Fatal(err)
	}
	s.h.processSegmentRecalculationRuns(t.Context())
}

// directions lists the efforts of a ride as version number and direction.
func (s *lapTestServer) directions(t *testing.T, segmentID, activityID string) string {
	t.Helper()
	var directions []string
	if err := s.pool.QueryRow(t.Context(), `
		SELECT COALESCE(array_agg(sv.version_number || CASE WHEN se.is_reverse THEN ' back' ELSE ' out' END ORDER BY se.started_at), '{}')
		FROM segment_efforts se JOIN segment_versions sv ON sv.id = se.segment_version_id
		WHERE se.segment_id = $1 AND se.activity_id = $2 AND se.superseded_at IS NULL`, segmentID, activityID).Scan(&directions); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprint(directions)
}

// newVersionFrom changes the segment with a new version and moves its start.
func (s *lapTestServer) newVersionFrom(t *testing.T, segmentID, changes string, from time.Time) {
	t.Helper()
	first := segmentCurrentVersionID(t, s.pool, segmentID)
	body := withSegmentStateJSON(t, s.h, segmentID, s.userID, false, `{`+changes+`,"version_change":`+changedSinceJSON(0, false)+`}`)
	s.request(t, http.MethodPut, "/api/v1/segments/"+segmentID, s.userID, body, http.StatusOK)
	second := segmentCurrentVersionID(t, s.pool, segmentID)
	for _, step := range []struct{ sql, id string }{
		{`UPDATE segment_versions SET valid_until_at = $2 WHERE id = $1`, first},
		{`UPDATE segment_versions SET valid_from_at = $2 WHERE id = $1`, second},
	} {
		if _, err := s.pool.Exec(t.Context(), step.sql, step.id, from); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCorrectSegmentDirection_DB(t *testing.T) {
	s := newLapTestServer(t)
	outAndBack := lapRide([][2]float64{{0, 0}, {400, 0}}, [][2]float64{{400, 0}, {0, 0}})
	now := time.Now()
	before, after := s.rideAt(t, outAndBack, now.AddDate(0, 0, -20)), s.rideAt(t, outAndBack, now.AddDate(0, 0, -1))
	other := *s
	other.userID = insertTestUser(t, s.pool)
	ofOther := other.rideAt(t, outAndBack, now.AddDate(0, 0, -1))
	var segment struct {
		ID                 string  `json:"id"`
		RecalculationRunID *string `json:"recalculation_run_id"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{"name":"Out and back","segment_type":"standard","bidirectional":true,
		"segment_type_meta":{"surface":"Asphalt"},"allowed_predicates":`+cyclingOnly+`,"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"}`, http.StatusCreated), &segment); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/segments/" + segment.ID
	s.newVersionFrom(t, segment.ID, `"name":"Out and back"`, now.AddDate(0, 0, -10))
	if _, err := s.pool.Exec(t.Context(), `UPDATE segments SET visibility = 'public' WHERE id = $1`, segment.ID); err != nil {
		t.Fatal(err)
	}
	s.recalculate(t, segment.ID)
	other.recalculate(t, segment.ID)
	expect := func(step, wantBefore, wantAfter string) {
		t.Helper()
		if got := s.directions(t, segment.ID, ofOther); got != wantAfter {
			t.Errorf("%s: ride of another user %s, want %s", step, got, wantAfter)
		}
		if gotBefore, gotAfter := s.directions(t, segment.ID, before), s.directions(t, segment.ID, after); gotBefore != wantBefore || gotAfter != wantAfter {
			t.Fatalf("%s: rides %s and %s, want %s and %s", step, gotBefore, gotAfter, wantBefore, wantAfter)
		}
	}
	expect("before the correction", "[1 out 1 back]", "[2 out 2 back]")

	var question struct {
		Code              string `json:"code"`
		Versions          int    `json:"versions"`
		State             string `json:"state"`
		ComparableDefault bool   `json:"comparable_default"`
		Changed           []struct {
			Field, Concerns string
			Old, New        any
		} `json:"changed"`
	}
	state := segmentStateForTest(t, s.h, segment.ID, s.userID)
	if err := json.Unmarshal(s.request(t, http.MethodPut, path, s.userID, `{"state":"`+state+`","name":"Not stored","bidirectional":false}`, http.StatusConflict), &question); err != nil {
		t.Fatal(err)
	}
	if question.Code != "segment_change_kind_required" || question.Versions != 2 || question.State != state || !question.ComparableDefault ||
		fmt.Sprint(question.Changed) != "[{bidirectional rules true false}]" {
		t.Errorf("question = %+v", question)
	}
	if name, _, _, bidirectional := s.stored(t, segment.ID); name != "Out and back" || !bidirectional {
		t.Errorf("stored without an answer: %q, bidirectional %v", name, bidirectional)
	}
	var refused struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodPut, path, s.userID, `{"state":"`+state+`","bidirectional":false,"new_version":true}`, http.StatusUnprocessableEntity), &refused); err != nil || refused.Code != "unsupported_field" {
		t.Errorf("former field: %+v, %v", refused, err)
	}

	correction := `{"state":"` + state + `","bidirectional":false,"version_change":{"kind":"correction"}}`
	if err := json.Unmarshal(s.request(t, http.MethodPut, path, s.userID, correction, http.StatusOK), &segment); err != nil || segment.RecalculationRunID == nil {
		t.Fatalf("correction: %+v, %v, want a run", segment, err)
	}
	s.h.processSegmentRecalculationRuns(t.Context())
	expect("after the correction", "[1 out 1 back]", "[2 out]")

	segment.RecalculationRunID = nil
	nextState := segmentStateForTest(t, s.h, segment.ID, s.userID)
	repeatCorrection := `{"state":"` + nextState + `","bidirectional":false,"version_change":{"kind":"correction"}}`
	if err := json.Unmarshal(s.request(t, http.MethodPut, path, s.userID, repeatCorrection, http.StatusOK), &segment); err != nil || segment.RecalculationRunID != nil {
		t.Errorf("repeated correction: %+v, %v, want no run", segment, err)
	}
}

func TestRefusedSegmentSettings_DB(t *testing.T) {
	s := newLapTestServer(t)
	var segment struct {
		ID        string  `json:"id"`
		ClimbType *string `json:"climb_type"`
	}
	if err := json.Unmarshal(s.request(t, http.MethodPost, "/api/v1/segments", s.userID, `{"name":"Limits","segment_type":"standard",
		"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0.0009,0],[0.0027,0]]}"}`, http.StatusCreated), &segment); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/segments/" + segment.ID
	refused := func(userID string, isAdmin bool, body string, status int, want string) {
		t.Helper()
		var problem struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(s.requestAs(t, http.MethodPut, path, userID, isAdmin, body, status), &problem); err != nil || problem.Code != want {
			t.Errorf("%s: code %q, %v, want %q", body, problem.Code, err, want)
		}
	}
	admin := insertTestUser(t, s.pool)
	refused(admin, true, `{"bidirectional":false,"version_change":{"kind":"correction"}}`, http.StatusForbidden, "segment_settings_owner_only")

	if _, err := s.pool.Exec(t.Context(), `UPDATE segments SET segment_type = 'lift', osm_lift_id = $2 WHERE id = $1`, segment.ID, time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	refused(s.userID, false, withSegmentStateJSON(t, s.h, segment.ID, s.userID, false, `{"bidirectional":false}`), http.StatusUnprocessableEntity, "segment_lift_managed")
	// Stored values are no change, also when a client sends all of them.
	if err := json.Unmarshal(s.request(t, http.MethodPut, path, s.userID, `{"name":"Renamed","segment_type":"lift"}`, http.StatusOK), &segment); err != nil || segment.ClimbType == nil {
		t.Fatalf("rename: %+v, %v", segment, err)
	}
	s.request(t, http.MethodPut, path, s.userID, fmt.Sprintf(`{"climb_type":%q,"segment_type":"lift"}`, *segment.ClimbType), http.StatusOK)
}
