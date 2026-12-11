package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Tests of the value decision API and the value_check of the activity
// detail, on the synthetic hike of recompute_value_totals_test.go.

func (e *rvtEnv) valueRouter() http.Handler {
	r := chi.NewRouter()
	r.Get("/api/v1/activities/{id}", e.h.GetActivity)
	r.Put("/api/v1/activities/{id}/value-decisions/{metric}", e.h.PutActivityValueDecision)
	r.Delete("/api/v1/activities/{id}/value-decisions/{metric}", e.h.DeleteActivityValueDecision)
	r.Post("/api/v1/activities/{id}/value-decisions/{metric}/acknowledge", e.h.AcknowledgeActivityValueDecision)
	r.Post("/api/v1/activities/{id}/value-decisions/{metric}/revert", e.h.RevertActivityValueDecision)
	r.Delete("/api/v1/activities/{id}/value-decisions/{metric}/transition", e.h.DismissActivityValueTransition)
	return r
}

// valueReq sends a request as userID; ifMatch "" sends no If-Match.
func (e *rvtEnv) valueReq(userID, method, path, ifMatch string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			e.t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rec := httptest.NewRecorder()
	e.valueRouter().ServeHTTP(rec, req)
	return rec
}

func (e *rvtEnv) putDecision(id string, m valuecheck.Metric, ifMatch string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.valueReq(e.userID, http.MethodPut, "/api/v1/activities/"+id+"/value-decisions/"+string(m), ifMatch, body)
}

func (e *rvtEnv) deleteDecision(id string, m valuecheck.Metric, ifMatch string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.valueReq(e.userID, http.MethodDelete, "/api/v1/activities/"+id+"/value-decisions/"+string(m), ifMatch, nil)
}

func (e *rvtEnv) acknowledge(id string, m valuecheck.Metric, ifMatch string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.valueReq(e.userID, http.MethodPost, "/api/v1/activities/"+id+"/value-decisions/"+string(m)+"/acknowledge", ifMatch, nil)
}

// detailValueCheck loads the activity detail and returns its value_check.
func (e *rvtEnv) detailValueCheck(id string) *database.ActivityValueCheck {
	e.t.Helper()
	rec := e.valueReq(e.userID, http.MethodGet, "/api/v1/activities/"+id, "", nil)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET detail: %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		ID         string                       `json:"id"`
		ValueCheck *database.ActivityValueCheck `json:"value_check"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		e.t.Fatalf("decode detail: %v", err)
	}
	if body.ID != id {
		e.t.Fatalf("detail id %q, want %q (activity fields missing)", body.ID, id)
	}
	if body.ValueCheck == nil {
		e.t.Fatalf("detail without value_check: %s", rec.Body.String())
	}
	return body.ValueCheck
}

func decodeValueCheck(t *testing.T, rec *httptest.ResponseRecorder) *database.ActivityValueCheck {
	t.Helper()
	var vc database.ActivityValueCheck
	if err := json.Unmarshal(rec.Body.Bytes(), &vc); err != nil {
		t.Fatalf("decode value check: %v (%s)", err, rec.Body.String())
	}
	return &vc
}

// problemCode returns the code of a problem response.
func problemCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var p struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode problem: %v (%s)", err, rec.Body.String())
	}
	return p.Code
}

func quoted(v int) string { return `"` + strconv.Itoa(v) + `"` }

func hasCandidate(m database.ActivityValueMetric, src valuecheck.Source) bool {
	for _, c := range m.Candidates {
		if c.Source == src {
			return true
		}
	}
	return false
}

func TestParseValueIfMatch(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want int
		set  bool
		ok   bool
	}{
		{"", 0, false, true},
		{"*", 0, false, true},
		{"3", 3, true, true},
		{`"3"`, 3, true, true},
		{`W/"0"`, 0, true, true},
		{` "12" `, 12, true, true},
		{`"-1"`, 0, false, false},
		{`"a"`, 0, false, false},
		{`"1", "2"`, 0, false, false},
		{`"3`, 0, false, false},
		{`""`, 0, false, false},
	} {
		v, ok := parseValueIfMatch(tc.raw)
		if ok != tc.ok || (v != nil) != tc.set || (v != nil && *v != tc.want) {
			t.Errorf("parseValueIfMatch(%q) = %v, %v; want %d set=%v ok=%v", tc.raw, v, ok, tc.want, tc.set, tc.ok)
		}
	}
}

// Detail read, PUT with If-Match, the 409 contract and the .meta companion.
func TestValueDecisionAPI_PutAndConflict(t *testing.T) {
	e, fs := newVCEnv(t)
	e.setSwitch(false)
	_, total := rvtTrack()
	fileDist := rvtRound(total * 0.5)
	id, fileID := e.activity(rvtFIT(t, fileDist))

	vc := e.detailValueCheck(id)
	d := vc.Distance
	if vc.Stale || d.EffectiveSource != valuecheck.SourceFile || d.Decision != nil || !rvtNear(d.FileValue, fileDist, 0.01) ||
		rvtStr(d.FileOrigin) != "device_session" || !hasCandidate(d, valuecheck.SourceGPS) || d.Version < 1 {
		t.Fatalf("detail distance = %+v stale %v, want file effective with gps candidate", d, vc.Stale)
	}
	if rvtStr(d.Verdict) != "impossible" || rvtStr(d.ReviewState) != "open" || d.Eligibility == nil {
		t.Fatalf("detail verdict %s review %s eligibility %v, want impossible open hint", rvtStr(d.Verdict), rvtStr(d.ReviewState), d.Eligibility)
	}
	v1 := d.Version

	rec := e.putDecision(id, valuecheck.MetricDistance, quoted(v1), map[string]string{"source": "gps"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT gps: %d %s", rec.Code, rec.Body.String())
	}
	got := decodeValueCheck(t, rec)
	d = got.Distance
	if d.EffectiveSource != valuecheck.SourceGPS || d.Decision == nil || d.Decision.Origin != valuecheck.OriginUser ||
		rvtStr(d.ReviewState) != "acknowledged" || d.Version != v1+1 || got.Stale {
		t.Fatalf("after PUT gps: %+v stale %v", d, got.Stale)
	}
	if et := rec.Header().Get("ETag"); et != quoted(v1+1) {
		t.Fatalf("ETag %q, want %q", et, quoted(v1+1))
	}
	if c := e.cols(id); !rvtNear(c.DistanceM, *d.EffectiveValue, 1e-6) || rvtStr(c.DistanceSource) != "computed" {
		t.Fatalf("columns distance %s mirror %s, want %s computed", rvtF(c.DistanceM), rvtStr(c.DistanceSource), rvtF(d.EffectiveValue))
	}
	if !hasMetaDecision(fs.metaDecisions(t, fileID), valuecheck.MetricDistance, valuecheck.SourceGPS) {
		t.Fatalf(".meta lists %+v, want the gps distance decision", fs.metaDecisions(t, fileID))
	}

	// Stale If-Match: 409 with the current state, nothing changes.
	rec = e.putDecision(id, valuecheck.MetricDistance, quoted(v1), map[string]string{"source": "file"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale If-Match: %d %s, want 409", rec.Code, rec.Body.String())
	}
	var conflict struct {
		Code       string                       `json:"code"`
		Status     int                          `json:"status"`
		ValueCheck *database.ActivityValueCheck `json:"value_check"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &conflict); err != nil {
		t.Fatalf("decode 409: %v", err)
	}
	if conflict.Code != valueCodeVersionConflict || conflict.Status != http.StatusConflict || conflict.ValueCheck == nil ||
		conflict.ValueCheck.Distance.Version != v1+1 || conflict.ValueCheck.Distance.EffectiveSource != valuecheck.SourceGPS {
		t.Fatalf("409 body %s", rec.Body.String())
	}
	if r, _ := e.row(id, valuecheck.MetricDistance); rvtStr(r.Source) != "gps" || r.Version != v1+1 {
		t.Fatalf("409 changed the row: %s v%d", rvtStr(r.Source), r.Version)
	}

	// The current version (bare form) and without If-Match both work.
	rec = e.putDecision(id, valuecheck.MetricDistance, strconv.Itoa(v1+1), map[string]string{"source": "file"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT file: %d %s", rec.Code, rec.Body.String())
	}
	if d := decodeValueCheck(t, rec).Distance; d.EffectiveSource != valuecheck.SourceFile || d.Decision == nil ||
		d.Decision.Source != valuecheck.SourceFile || !rvtNear(e.cols(id).DistanceM, fileDist, 0.01) {
		t.Fatalf("after PUT file: %+v", d)
	}
	if !hasMetaDecision(fs.metaDecisions(t, fileID), valuecheck.MetricDistance, valuecheck.SourceFile) {
		t.Fatalf(".meta lists %+v, want the file distance decision", fs.metaDecisions(t, fileID))
	}
	rec = e.putDecision(id, valuecheck.MetricMovingTime, "", map[string]string{"source": "recording"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT moving time recording: %d %s", rec.Code, rec.Body.String())
	}
	if d := decodeValueCheck(t, rec).MovingTime; d.EffectiveSource != valuecheck.SourceRecording {
		t.Fatalf("moving time %+v, want recording", d)
	}
}

// Validation: unknown metric/source, a source that does not fit the
// metric, malformed If-Match, group without sibling, a foreign activity.
func TestValueDecisionAPI_BadRequests(t *testing.T) {
	e, _ := newVCEnv(t)
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))
	before, _ := e.row(id, valuecheck.MetricDistance)

	for _, tc := range []struct {
		name    string
		metric  valuecheck.Metric
		ifMatch string
		body    any
		code    string
	}{
		{"unknown metric", "speed", "", map[string]string{"source": "file"}, valueCodeInvalidMetric},
		{"unknown source", valuecheck.MetricDistance, "", map[string]string{"source": "barometer"}, valueCodeInvalidSource},
		{"source for another metric", valuecheck.MetricElevation, "", map[string]string{"source": "gps"}, valueCodeInvalidDecision},
		{"dem for distance", valuecheck.MetricDistance, "", map[string]string{"source": "dem"}, valueCodeInvalidDecision},
		{"group without sibling", valuecheck.MetricDistance, "", map[string]string{"source": "group"}, valueCodeInvalidDecision},
		{"sibling with gps", valuecheck.MetricDistance, "", map[string]string{"source": "gps", "source_activity_id": id}, valueCodeInvalidDecision},
		{"sibling not an id", valuecheck.MetricDistance, "", map[string]string{"source": "group", "source_activity_id": "x"}, valueCodeInvalidDecision},
		{"malformed If-Match", valuecheck.MetricDistance, `"1", "2"`, map[string]string{"source": "file"}, valueCodeInvalidIfMatch},
	} {
		rec := e.putDecision(id, tc.metric, tc.ifMatch, tc.body)
		if rec.Code != http.StatusBadRequest || problemCode(t, rec) != tc.code {
			t.Errorf("%s: %d %s, want 400 %s", tc.name, rec.Code, rec.Body.String(), tc.code)
		}
	}
	if rec := e.putDecision(id, valuecheck.MetricDistance, "", "not an object"); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid body: %d", rec.Code)
	}
	for _, m := range []string{"speed"} {
		if rec := e.valueReq(e.userID, http.MethodDelete, "/api/v1/activities/"+id+"/value-decisions/"+m, "", nil); rec.Code != http.StatusBadRequest {
			t.Errorf("DELETE %s: %d", m, rec.Code)
		}
		if rec := e.valueReq(e.userID, http.MethodPost, "/api/v1/activities/"+id+"/value-decisions/"+m+"/acknowledge", "", nil); rec.Code != http.StatusBadRequest {
			t.Errorf("acknowledge %s: %d", m, rec.Code)
		}
	}

	// Another user's activity is not found, for every route.
	other := insertTestUser(t, e.pool)
	base := "/api/v1/activities/" + id + "/value-decisions/distance"
	for _, rq := range []struct{ method, path string }{
		{http.MethodPut, base}, {http.MethodDelete, base}, {http.MethodPost, base + "/acknowledge"},
		{http.MethodGet, "/api/v1/activities/" + id},
	} {
		if rec := e.valueReq(other, rq.method, rq.path, "", map[string]string{"source": "gps"}); rec.Code != http.StatusNotFound {
			t.Errorf("foreign %s %s: %d, want 404", rq.method, rq.path, rec.Code)
		}
	}
	if after, _ := e.row(id, valuecheck.MetricDistance); after.Version != before.Version || rvtStr(after.Source) != rvtStr(before.Source) {
		t.Fatalf("refused requests changed the row: %+v → %+v", before, after)
	}
}

// The elevation model through the decision API: PUT dem queues the rewrite
// (202, the transition pending in value_check), a repeated PUT bumps the
// same row, the job applies it, PUT dem while applied changes nothing, and
// PUT recording / DELETE while applied queue the switch-back.
func TestValueDecisionAPI_DEMTransitions(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))
	rvtDEMTile(t, e, 830)
	capabilities.InvalidateCache()
	t.Cleanup(capabilities.InvalidateCache)

	if a := e.detailValueCheck(id).Elevation.DEMAvailability; a == nil || !a.Available || a.Applied || a.Reason != "" {
		t.Fatalf("dem_availability %+v, want available", a)
	}
	rec := e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "dem"})
	jobID := vdAccepted(t, rec)
	if running := e.vtrRunningJobID(); jobID != running {
		t.Fatalf("job id %q, want the running job %q", jobID, running)
	}
	tr := e.detailValueCheck(id).Elevation.Transition
	if tr == nil || tr.State != database.ValueTransitionPending || tr.TargetSource == nil || *tr.TargetSource != valuecheck.SourceDEM || tr.Clear {
		t.Fatalf("transition %+v, want pending dem", tr)
	}
	first := tr.RequestedAt
	if jobID2 := vdAccepted(t, e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "dem"})); jobID2 != jobID {
		t.Fatalf("second PUT job %q, want the running %q", jobID2, jobID)
	}
	if n := e.vtrCount(`SELECT count(*) FROM activity_value_transitions WHERE activity_id = $1`, id); n != 1 {
		t.Fatalf("transition rows = %d, want 1", n)
	}
	if tr := e.detailValueCheck(id).Elevation.Transition; tr == nil || !tr.RequestedAt.After(first) {
		t.Fatalf("second PUT did not bump the row: %+v (first %s)", tr, first)
	}

	if _, err := e.vtrRun(vtrTTL); err != nil {
		t.Fatalf("run: %v", err)
	}
	vc := e.detailValueCheck(id)
	if vc.Elevation.EffectiveSource != valuecheck.SourceDEM || vc.Elevation.Transition != nil {
		t.Fatalf("after the job: effective %s transition %+v, want dem without transition", vc.Elevation.EffectiveSource, vc.Elevation.Transition)
	}
	if a := vc.Elevation.DEMAvailability; a == nil || !a.Available || !a.Applied {
		t.Fatalf("dem_availability %+v, want available and applied", a)
	}
	before, _ := e.row(id, valuecheck.MetricElevation)
	rec = e.putDecision(id, valuecheck.MetricElevation, quoted(before.Version), map[string]string{"source": "dem"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT dem while applied: %d %s", rec.Code, rec.Body.String())
	}
	if after, _ := e.row(id, valuecheck.MetricElevation); after.Version != before.Version {
		t.Fatalf("PUT dem while applied changed the row: v%d → v%d", before.Version, after.Version)
	}

	// Away from dem: recording and clear queue the switch-back.
	vdAccepted(t, e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "recording"}))
	if tr := e.detailValueCheck(id).Elevation.Transition; tr == nil || tr.TargetSource == nil || *tr.TargetSource != valuecheck.SourceRecording {
		t.Fatalf("transition %+v, want pending recording", tr)
	}
	vdAccepted(t, e.deleteDecision(id, valuecheck.MetricElevation, ""))
	if tr := e.detailValueCheck(id).Elevation.Transition; tr == nil || !tr.Clear || tr.TargetSource != nil {
		t.Fatalf("transition %+v, want pending clear", tr)
	}
	// Other metrics stay synchronous.
	if rec := e.putDecision(id, valuecheck.MetricDistance, "", map[string]string{"source": "gps"}); rec.Code != http.StatusOK {
		t.Fatalf("PUT distance gps while dem: %d %s", rec.Code, rec.Body.String())
	}
}

// vdAccepted checks a 202 {job_id, status: "started"} and returns the job id.
func vdAccepted(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d (%s), want 202", rec.Code, rec.Body.String())
	}
	var body struct {
		JobID  string `json:"job_id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.JobID == "" || body.Status != "started" {
		t.Fatalf("202 body %s (%v), want job_id and status started", rec.Body.String(), err)
	}
	return body.JobID
}

// vtrRunningJobID returns the user's running value_transition job ("" without one).
func (e *rvtEnv) vtrRunningJobID() string {
	e.t.Helper()
	var id string
	err := e.pool.QueryRow(e.ctx, `
		SELECT id::text FROM background_jobs WHERE user_id = $1 AND job_type = $2 AND status = 'running'`,
		e.userID, database.JobTypeValueTransition).Scan(&id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		e.t.Fatal(err)
	}
	return id
}

// Acknowledge marks an open hint as seen; a re-check keeps it.
func TestValueDecisionAPI_Acknowledge(t *testing.T) {
	e, _ := newVCEnv(t)
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total*0.5)))

	r, _ := e.row(id, valuecheck.MetricDistance)
	if rvtStr(r.Review) != "open" {
		t.Fatalf("hint review %s, want open", rvtStr(r.Review))
	}
	if rec := e.acknowledge(id, valuecheck.MetricDistance, quoted(r.Version+5)); rec.Code != http.StatusConflict {
		t.Fatalf("acknowledge with stale If-Match: %d", rec.Code)
	}
	rec := e.acknowledge(id, valuecheck.MetricDistance, quoted(r.Version))
	if rec.Code != http.StatusOK {
		t.Fatalf("acknowledge: %d %s", rec.Code, rec.Body.String())
	}
	d := decodeValueCheck(t, rec).Distance
	if rvtStr(d.ReviewState) != "acknowledged" || d.AcknowledgedAt == nil || d.Version != r.Version+1 || d.Decision != nil {
		t.Fatalf("after acknowledge: %+v", d)
	}
	// Idempotent.
	if rec := e.acknowledge(id, valuecheck.MetricDistance, ""); rec.Code != http.StatusOK || decodeValueCheck(t, rec).Distance.Version != r.Version+1 {
		t.Fatalf("second acknowledge: %d %s", rec.Code, rec.Body.String())
	}

	// A re-check (fresh cache) and a reprocess keep the acknowledgement.
	e.exec(`DELETE FROM activity_value_check_cache WHERE activity_id = $1`, id)
	if _, err := e.h.DB.ApplyActivityTotals(e.ctx, id, database.TotalsOptions{}); err != nil {
		t.Fatalf("re-check: %v", err)
	}
	e.reprocess(id, "streams", "metrics")
	if r2, _ := e.row(id, valuecheck.MetricDistance); rvtStr(r2.Review) != "acknowledged" || r2.Version != r.Version+1 {
		t.Fatalf("after re-check: review %s v%d, want acknowledged v%d", rvtStr(r2.Review), r2.Version, r.Version+1)
	}

	// Elevation is plausible: nothing to acknowledge.
	if rec := e.acknowledge(id, valuecheck.MetricElevation, ""); rec.Code != http.StatusUnprocessableEntity || problemCode(t, rec) != valueCodeNothingToAcknowledge {
		t.Fatalf("acknowledge plausible: %d %s", rec.Code, rec.Body.String())
	}
}

// POST …/revert takes back the automatic correction: the file value applies
// again, the finding stays open as a hint, a re-check under the switch makes
// no new automatic correction, and the user can still apply or ignore it.
func TestValueDecisionAPI_Revert(t *testing.T) {
	e, fs := newVCEnv(t)
	e.setSwitch(true)
	_, total := rvtTrack()
	file := rvtRound(total * 0.5)
	id, fileID := e.activity(rvtFIT(t, file))
	revert := func(ifMatch string) *httptest.ResponseRecorder {
		return e.valueReq(e.userID, http.MethodPost, "/api/v1/activities/"+id+"/value-decisions/distance/revert", ifMatch, nil)
	}

	r, _ := e.row(id, valuecheck.MetricDistance)
	if rvtStr(r.Origin) != "auto" {
		t.Fatalf("after import: %s, want auto", rvtStr(r.Origin))
	}
	if rec := revert(quoted(r.Version + 5)); rec.Code != http.StatusConflict {
		t.Fatalf("revert with stale If-Match: %d", rec.Code)
	}
	rec := revert(quoted(r.Version))
	if rec.Code != http.StatusOK {
		t.Fatalf("revert: %d %s", rec.Code, rec.Body.String())
	}
	d := decodeValueCheck(t, rec).Distance
	if d.Decision != nil || d.EffectiveSource != valuecheck.SourceFile || rvtStr(d.ReviewState) != "open" ||
		d.Verdict == nil || *d.Verdict != string(valuecheck.VerdictImpossible) || d.Suggested == nil || d.Suggested.Source != valuecheck.SourceGPS {
		t.Fatalf("after revert: %+v, want an open hint with the gps suggestion", d)
	}
	if c := e.cols(id); rvtStr(c.DistanceSource) != "device" || c.DistanceM == nil || *c.DistanceM != file {
		t.Fatalf("column %v %s, want the file value", c.DistanceM, rvtStr(c.DistanceSource))
	}
	for _, md := range fs.metaDecisions(t, fileID) {
		if md.Metric == string(valuecheck.MetricDistance) {
			t.Fatalf(".meta still lists %+v", md)
		}
	}

	// A re-check under the switch makes no new automatic correction.
	e.exec(`DELETE FROM activity_value_check_cache WHERE activity_id = $1`, id)
	if _, err := e.h.DB.ApplyActivityTotals(e.ctx, id, database.TotalsOptions{}); err != nil {
		t.Fatalf("re-check: %v", err)
	}
	if r2, _ := e.row(id, valuecheck.MetricDistance); r2.Origin != nil || rvtStr(r2.Review) != "open" {
		t.Fatalf("after re-check: %s/%s, want an open hint", rvtStr(r2.Origin), rvtStr(r2.Review))
	}

	// Nothing left to take back.
	if rec := revert(""); rec.Code != http.StatusUnprocessableEntity || problemCode(t, rec) != valueCodeNothingToRevert {
		t.Fatalf("second revert: %d %s", rec.Code, rec.Body.String())
	}
	// The hint can still be applied.
	if rec := e.putDecision(id, valuecheck.MetricDistance, "", map[string]string{"source": "gps"}); rec.Code != http.StatusOK ||
		decodeValueCheck(t, rec).Distance.Decision == nil {
		t.Fatalf("apply after revert: %d %s", rec.Code, rec.Body.String())
	}
	// The user's own decision is not taken back, also when its file value
	// is not known (a carried-over correction).
	e.exec(`UPDATE activity_value_decisions SET file_value = NULL, file_origin = NULL
		WHERE activity_id = $1 AND metric = 'distance'`, id)
	if rec := revert(""); rec.Code != http.StatusUnprocessableEntity || problemCode(t, rec) != valueCodeNothingToRevert {
		t.Fatalf("revert of the user's decision: %d %s", rec.Code, rec.Body.String())
	}
	if r3, _ := e.row(id, valuecheck.MetricDistance); rvtStr(r3.Origin) != "user" || rvtStr(r3.Source) != "gps" {
		t.Fatalf("after refused revert: %s/%s, want the user's gps decision", rvtStr(r3.Origin), rvtStr(r3.Source))
	}
}

// DELETE gives the metric back to the policy: under the switch the
// implausible file distance gets an automatic decision again.
func TestValueDecisionAPI_DeleteYieldsAuto(t *testing.T) {
	e, fs := newVCEnv(t)
	e.setSwitch(true)
	_, total := rvtTrack()
	id, fileID := e.activity(rvtFIT(t, rvtRound(total*0.5)))

	if r, _ := e.row(id, valuecheck.MetricDistance); rvtStr(r.Origin) != "auto" || rvtStr(r.Source) != "gps" {
		t.Fatalf("after import: %s/%s, want auto gps", rvtStr(r.Origin), rvtStr(r.Source))
	}
	rec := e.putDecision(id, valuecheck.MetricDistance, "", map[string]string{"source": "file"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT file: %d %s", rec.Code, rec.Body.String())
	}
	v := decodeValueCheck(t, rec).Distance.Version

	rec = e.deleteDecision(id, valuecheck.MetricDistance, quoted(v))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE: %d %s", rec.Code, rec.Body.String())
	}
	d := decodeValueCheck(t, rec).Distance
	if d.Decision == nil || d.Decision.Origin != valuecheck.OriginAuto || d.EffectiveSource != valuecheck.SourceGPS ||
		rvtStr(d.ReviewState) != "open" || d.Version != v+1 {
		t.Fatalf("after DELETE: %+v, want auto gps open", d)
	}
	if c := e.cols(id); rvtStr(c.DistanceSource) != "computed" {
		t.Fatalf("mirror %s, want computed", rvtStr(c.DistanceSource))
	}
	if ds := fs.metaDecisions(t, fileID); hasMetaDecision(ds, valuecheck.MetricDistance, valuecheck.SourceFile) {
		t.Fatalf(".meta still lists the removed file decision: %+v", ds)
	}
	// Deleting again (no user decision left) re-evaluates to the same state.
	if rec := e.deleteDecision(id, valuecheck.MetricDistance, quoted(v)); rec.Code != http.StatusConflict {
		t.Fatalf("DELETE with old version: %d", rec.Code)
	}
}

// After a sibling change the detail reports stale, refreshes
// the cache and leaves the decision row and the totals alone.
func TestValueDecisionAPI_DetailStaleAfterSiblingChange(t *testing.T) {
	e, _ := newVCEnv(t)
	e.setSwitch(false)
	_, total := rvtTrack()
	own, _ := e.activity(rvtFIT(t, rvtRound(total*0.5)))
	sib, _ := e.activity(rvtFIT(t, rvtRound(total)))
	var groupID string
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, e.userID).Scan(&groupID); err != nil {
		t.Fatalf("group: %v", err)
	}
	e.exec(`INSERT INTO recording_group_members (group_id, activity_id, is_fused)
	        SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, groupID, []string{own, sib})

	vc := e.detailValueCheck(own)
	if !hasCandidate(vc.Distance, valuecheck.SourceGroup) {
		t.Fatalf("no group candidate: %+v", vc.Distance.Candidates)
	}
	rec := e.putDecision(own, valuecheck.MetricDistance, quoted(vc.Distance.Version),
		map[string]string{"source": "group", "source_activity_id": sib})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT group: %d %s", rec.Code, rec.Body.String())
	}
	got := decodeValueCheck(t, rec)
	if got.Stale || got.Distance.EffectiveSource != valuecheck.SourceGroup || got.Distance.Decision.SourceActivityID != sib {
		t.Fatalf("after PUT group: %+v stale %v", got.Distance, got.Stale)
	}
	if vc := e.detailValueCheck(own); vc.Stale {
		t.Fatalf("detail stale right after the decision")
	}

	rowBefore, _ := e.row(own, valuecheck.MetricDistance)
	colsBefore := e.cols(own)
	hash := func() string {
		var h string
		if err := e.pool.QueryRow(e.ctx, `SELECT input_hash FROM activity_value_check_cache WHERE activity_id = $1`, own).Scan(&h); err != nil {
			t.Fatalf("cache hash: %v", err)
		}
		return h
	}
	hashBefore := hash()

	// The sibling leaves the group.
	e.exec(`DELETE FROM recording_group_members WHERE activity_id = $1`, sib)
	vc = e.detailValueCheck(own)
	if !vc.Stale || hasCandidate(vc.Distance, valuecheck.SourceGroup) {
		t.Fatalf("after sibling change: stale %v candidates %+v, want stale without group candidate", vc.Stale, vc.Distance.Candidates)
	}
	if vc.Distance.EffectiveSource != valuecheck.SourceGroup || vc.Distance.Fallback {
		t.Fatalf("detail reports %+v, want the stored group decision", vc.Distance)
	}
	rowAfter, _ := e.row(own, valuecheck.MetricDistance)
	colsAfter := e.cols(own)
	if rowAfter.Version != rowBefore.Version || rvtStr(rowAfter.Reason) != rvtStr(rowBefore.Reason) ||
		rvtF(colsAfter.DistanceM) != rvtF(colsBefore.DistanceM) || rvtStr(colsAfter.DistanceSource) != rvtStr(colsBefore.DistanceSource) {
		t.Fatalf("the detail read wrote: row v%d→v%d, distance %s→%s", rowBefore.Version, rowAfter.Version,
			rvtF(colsBefore.DistanceM), rvtF(colsAfter.DistanceM))
	}
	if hash() == hashBefore {
		t.Fatalf("the detail read did not refresh the check cache")
	}
	// The next re-check applies the fallback; the detail is fresh again.
	if _, err := e.h.DB.ApplyActivityTotals(e.ctx, own, database.TotalsOptions{}); err != nil {
		t.Fatalf("re-check: %v", err)
	}
	vc = e.detailValueCheck(own)
	if vc.Stale || !vc.Distance.Fallback || vc.Distance.EffectiveSource != valuecheck.SourceFile {
		t.Fatalf("after re-check: stale %v %+v, want the fallback", vc.Stale, vc.Distance)
	}
}

// file (PUT) and DELETE on a distance whose imported value is not stored
// re-read the original file in a value_transition job (202).
func TestValueDecisionAPI_UnknownFileDistanceRunsJob(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	fileDist := rvtRound(total * 0.5)

	migrate := func(id string) {
		e.exec(`DELETE FROM activity_value_decisions WHERE activity_id = $1 AND metric = 'distance'`, id)
		e.exec(`UPDATE activities SET distance_m = $2, distance_source = 'computed' WHERE id = $1`, id, total)
		e.exec(`
			INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin,
				applied_value, reason_code, algorithm_version, review_state, acknowledged_at)
			VALUES ($1, $2, 'distance', 'gps', 'user', $3, 'migrated', 1, 'acknowledged', now())`,
			id, e.userID, total)
	}
	wait := func(rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusAccepted {
			t.Fatalf("status %d (%s), want 202", rec.Code, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["job_id"] == "" {
			t.Fatalf("body %s, want job_id", rec.Body.String())
		}
		jobID, err := e.vtrRun(vtrTTL)
		if err != nil || jobID != body["job_id"] {
			t.Fatalf("ran job %s (%v), the request started %s", jobID, err, body["job_id"])
		}
		if status, _, failed := e.vtrJob(jobID); status != "completed" || failed != 0 {
			t.Fatalf("job %s failed %d", status, failed)
		}
	}

	id, _ := e.activity(rvtFIT(t, fileDist))
	migrate(id)
	if rec := e.putDecision(id, valuecheck.MetricDistance, quoted(7), map[string]string{"source": "file"}); rec.Code != http.StatusConflict {
		t.Fatalf("stale If-Match on the job path: %d %s", rec.Code, rec.Body.String())
	}
	wait(e.putDecision(id, valuecheck.MetricDistance, quoted(1), map[string]string{"source": "file"}))
	r, _ := e.row(id, valuecheck.MetricDistance)
	if rvtStr(r.Source) != "file" || rvtStr(r.Origin) != "user" || !rvtNear(e.cols(id).DistanceM, fileDist, 0.01) {
		t.Fatalf("after PUT file job: %s/%s distance %s", rvtStr(r.Source), rvtStr(r.Origin), rvtF(e.cols(id).DistanceM))
	}

	id2, _ := e.activity(rvtFIT(t, fileDist))
	migrate(id2)
	wait(e.deleteDecision(id2, valuecheck.MetricDistance, ""))
	r, _ = e.row(id2, valuecheck.MetricDistance)
	if r.Source != nil || !rvtNear(r.FileValue, fileDist, 0.01) || rvtStr(e.cols(id2).DistanceSource) != "device" {
		t.Fatalf("after DELETE job: decision %s file %s mirror %s", rvtStr(r.Source), rvtF(r.FileValue), rvtStr(e.cols(id2).DistanceSource))
	}
}
