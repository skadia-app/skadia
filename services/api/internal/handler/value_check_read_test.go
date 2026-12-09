package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Tests of the value check reads (GET …/value-check, …/value-check/status,
// …/value-check/open-parts in value_check_open_parts_test.go)
// and of GET /value-jobs/{id}, on the synthetic hike of
// recompute_value_totals_test.go.

// vcrGet sends a GET as userID through the read routes.
func (e *rvtEnv) vcrGet(userID, path string) *httptest.ResponseRecorder {
	e.t.Helper()
	r := chi.NewRouter()
	r.Get("/api/v1/activities/{id}", e.h.GetActivity)
	r.Get("/api/v1/activities/{id}/value-check", e.h.GetActivityValueCheck)
	r.Get("/api/v1/activities/{id}/value-check/status", e.h.GetActivityValueCheckStatus)
	r.Get("/api/v1/activities/{id}/value-check/open-parts", e.h.GetActivityValueCheckOpenParts)
	r.Get("/api/v1/value-jobs/{id}", e.h.GetValueJob)
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// vcrValueCheck reads GET …/value-check and returns its value_check.
func (e *rvtEnv) vcrValueCheck(id string) *database.ActivityValueCheck {
	e.t.Helper()
	rec := e.vcrGet(e.userID, "/api/v1/activities/"+id+"/value-check")
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET value-check: %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		ValueCheck *database.ActivityValueCheck `json:"value_check"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.ValueCheck == nil {
		e.t.Fatalf("GET value-check body %s (%v)", rec.Body.String(), err)
	}
	return body.ValueCheck
}

// vcrStatus reads GET …/value-check/status.
func (e *rvtEnv) vcrStatus(id string) database.ValueCheckStatus {
	e.t.Helper()
	rec := e.vcrGet(e.userID, "/api/v1/activities/"+id+"/value-check/status")
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET value-check/status: %d %s", rec.Code, rec.Body.String())
	}
	var st database.ValueCheckStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		e.t.Fatalf("decode status %s: %v", rec.Body.String(), err)
	}
	for _, m := range []valuecheck.Metric{valuecheck.MetricDistance, valuecheck.MetricElevation, valuecheck.MetricMovingTime} {
		if _, ok := st.Metrics[m]; !ok {
			e.t.Fatalf("status without metric %s: %s", m, rec.Body.String())
		}
	}
	return st
}

// vcrRecomputeQueued puts the activity into the derived recompute queue.
func (e *rvtEnv) vcrRecomputeQueued(id string) {
	e.t.Helper()
	e.exec(`
		INSERT INTO activity_derived_recompute_queue (activity_id, user_id) VALUES ($1, $2)
		ON CONFLICT (activity_id) DO NOTHING`, id, e.userID)
}

// A notable distance hint suggests the gps candidate; a stored reason that
// the current result no longer leads with suggests nothing. The derived
// recompute queue row shows as recompute_pending in the detail, the value
// check read and the status read until FinishDerivedRecompute drops it.
func TestValueCheckRead_SuggestedAndRecomputePending(t *testing.T) {
	e, _ := newVCEnv(t)
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total*1.15)))

	vc := e.vcrValueCheck(id)
	d := vc.Distance
	if rvtStr(d.Verdict) != string(valuecheck.VerdictNotable) || rvtStr(d.ReasonCode) != string(valuecheck.RuleDistDiffers) {
		t.Fatalf("distance verdict %s reason %s, want the notable dist_differs hint", rvtStr(d.Verdict), rvtStr(d.ReasonCode))
	}
	if d.Suggested == nil || d.Suggested.Source != valuecheck.SourceGPS || d.Suggested.SourceActivityID != "" {
		t.Fatalf("distance suggested %+v, want gps", d.Suggested)
	}
	if det := e.detailValueCheck(id); det.Distance.Suggested == nil || det.Distance.Suggested.Source != valuecheck.SourceGPS {
		t.Fatalf("detail suggested %+v, want gps", det.Distance.Suggested)
	}
	if vc.Elevation.Suggested != nil && vc.Elevation.Suggested.Source == valuecheck.SourceDEM {
		t.Fatal("elevation suggests the elevation model")
	}

	// The stored row names another reason than the current result.
	e.exec(`UPDATE activity_value_decisions SET reason_code = $3 WHERE activity_id = $1 AND metric = $2`,
		id, string(valuecheck.MetricDistance), string(valuecheck.RuleDistFrozen))
	if d := e.vcrValueCheck(id).Distance; rvtStr(d.ReasonCode) != string(valuecheck.RuleDistFrozen) || d.Suggested != nil {
		t.Fatalf("stored reason %s suggested %+v, want dist_frozen without suggestion", rvtStr(d.ReasonCode), d.Suggested)
	}

	e.vcrRecomputeQueued(id)
	if !e.vcrValueCheck(id).RecomputePending || !e.detailValueCheck(id).RecomputePending || !e.vcrStatus(id).RecomputePending {
		t.Fatal("recompute_pending false with a queue row")
	}
	items, err := e.h.DB.ClaimDerivedRecompute(e.ctx, e.userID, 10, nil)
	if err != nil || len(items) != 1 || items[0].ActivityID != id {
		t.Fatalf("claim = %+v, %v; want the activity", items, err)
	}
	// A failed attempt keeps the row.
	if dropped, err := e.h.DB.FinishDerivedRecompute(e.ctx, items[0], "synthetic failure"); err != nil || dropped {
		t.Fatalf("finish with failure: dropped %t, %v", dropped, err)
	}
	if !e.vcrStatus(id).RecomputePending {
		t.Fatal("recompute_pending false after a failed attempt")
	}
	if _, err := e.h.DB.FinishDerivedRecompute(e.ctx, items[0], ""); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if e.vcrValueCheck(id).RecomputePending || e.detailValueCheck(id).RecomputePending || e.vcrStatus(id).RecomputePending {
		t.Fatal("recompute_pending true after FinishDerivedRecompute")
	}
}

// vcrQueryLog records the SQL of every statement on its pool.
type vcrQueryLog struct {
	mu  sync.Mutex
	sql []string
}

func (l *vcrQueryLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.mu.Lock()
	l.sql = append(l.sql, data.SQL)
	l.mu.Unlock()
	return ctx
}

func (l *vcrQueryLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func vcrTracedDB(t *testing.T, log *vcrQueryLog) *database.DB {
	t.Helper()
	config, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatalf("parse test DSN: %v", err)
	}
	config.ConnConfig.Tracer = log
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("pgxpool.NewWithConfig: %v", err)
	}
	t.Cleanup(pool.Close)
	return &database.DB{Pool: pool}
}

// The status read returns the versions of the decision rows (0 without a
// row) and reads neither streams, nor the check cache, nor the elevation
// model tiles (no check, no DEMCoverage). A multisport parent gets null
// metrics, like its null value check. A malformed id is 404.
func TestValueCheckRead_StatusIsLight(t *testing.T) {
	e, _ := newVCEnv(t)
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total*0.5)))
	e.exec(`DELETE FROM activity_value_decisions WHERE activity_id = $1 AND metric = $2`, id, string(valuecheck.MetricMovingTime))

	vc := e.vcrValueCheck(id)
	st := e.vcrStatus(id)
	if st.Metrics[valuecheck.MetricDistance].Version != vc.Distance.Version || vc.Distance.Version < 1 ||
		st.Metrics[valuecheck.MetricElevation].Version != vc.Elevation.Version ||
		st.Metrics[valuecheck.MetricMovingTime].Version != 0 || st.Metrics[valuecheck.MetricMovingTime].Transition != nil {
		t.Fatalf("status %+v, value check versions %d/%d/%d", st, vc.Distance.Version, vc.Elevation.Version, vc.MovingTime.Version)
	}

	log := &vcrQueryLog{}
	traced := vcrTracedDB(t, log)
	got, err := traced.GetValueCheckStatus(e.ctx, id)
	if err != nil || got.Metrics[valuecheck.MetricDistance].Version != vc.Distance.Version {
		t.Fatalf("GetValueCheckStatus = %+v, %v", got, err)
	}
	var reads []string
	for _, sql := range log.sql {
		low := strings.ToLower(sql)
		for _, banned := range []string{"activity_streams", "dem.", "raster", "value_check_cache"} {
			if strings.Contains(low, banned) {
				t.Errorf("status read ran %q (contains %s)", sql, banned)
			}
		}
		if strings.Contains(low, "select") {
			reads = append(reads, sql)
		}
	}
	// The target check and the three reads.
	if len(reads) != 4 {
		t.Errorf("status read ran %d selects, want 4: %q", len(reads), reads)
	}

	parent := uuid.NewString()
	e.exec(`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'multisport', $3)`,
		parent, e.userID, rvtStart.Add(-48*time.Hour))
	e.exec(`INSERT INTO activities (id, user_id, sport_type, started_at, parent_id) VALUES ($1, $2, 'running', $3, $4)`,
		uuid.NewString(), e.userID, rvtStart.Add(-48*time.Hour), parent)
	rec := e.vcrGet(e.userID, "/api/v1/activities/"+parent+"/value-check/status")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"recompute_pending":false,"metrics":null}` {
		t.Fatalf("parent status: %d %s, want 200 with null metrics", rec.Code, rec.Body.String())
	}
	rec = e.vcrGet(e.userID, "/api/v1/activities/"+parent+"/value-check")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"value_check":null`) {
		t.Fatalf("parent value check: %d %s, want 200 with null", rec.Code, rec.Body.String())
	}

	other := insertTestUser(t, e.pool)
	for _, p := range []string{"/value-check", "/value-check/status"} {
		if rec := e.vcrGet(other, "/api/v1/activities/"+id+p); rec.Code != http.StatusNotFound {
			t.Fatalf("other user %s: %d, want 404", p, rec.Code)
		}
		if rec := e.vcrGet(e.userID, "/api/v1/activities/not-an-id"+p); rec.Code != http.StatusNotFound {
			t.Fatalf("malformed id %s: %d %s, want 404", p, rec.Code, rec.Body.String())
		}
	}
}

// transition.split.done is false while the split step has not run and
// true after it, in the value check read and the status read alike.
func TestValueCheckRead_SplitDone(t *testing.T) {
	e := newSTSEnv(t)
	id, recorded := e.stsDEMActivity()
	at := rvtStart.Add(splitAtOffset)
	acc := e.stsAccepted(e.stsPostSplit(id, at, true))

	splitDone := func(stage string, want bool) {
		t.Helper()
		vt := e.vcrValueCheck(id).Elevation.Transition
		st := e.vcrStatus(id).Metrics[valuecheck.MetricElevation].Transition
		for what, tr := range map[string]*database.ActivityValueTransition{"value check": vt, "status": st} {
			if tr == nil || tr.Split == nil || tr.Split.NewActivityID != acc.NewActivityID || tr.Split.Done != want ||
				tr.State != database.ValueTransitionPending {
				t.Fatalf("%s %s: transition %+v, want pending split done=%t", stage, what, tr, want)
			}
		}
	}
	splitDone("before the restore", false)
	item := e.stsClaim()
	if _, res := e.h.restoreAltitudeForSplit(e.ctx, item); res != nil {
		t.Fatalf("restore step: %+v", res)
	}
	splitDone("after the restore", false)
	if res := e.h.splitForTransition(e.ctx, item); res != nil {
		t.Fatalf("split step: %+v", res)
	}
	splitDone("after the split", true)

	if counts := e.vsbRun(); counts.Failed != 0 {
		t.Fatalf("resumed job counts %+v, want no failure", counts)
	}
	e.stsAfterOneStep(id, acc.NewActivityID, recorded, at)
	if tr := e.vcrStatus(id).Metrics[valuecheck.MetricElevation].Transition; tr != nil {
		t.Fatalf("status transition %+v after the split, want none", tr)
	}
}

// GET /value-jobs/{id}: the owner's value_check job with its counts; 404
// for another user, another job type and an id that is not a job id.
func TestValueJobStatus(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	jobID, ok, err := e.h.DB.InsertLeaseJob(e.ctx, e.userID, database.JobTypeValueCheck, nil)
	if err != nil || !ok {
		t.Fatalf("insert value_check job: %t, %v", ok, err)
	}
	rec := e.vcrGet(e.userID, "/api/v1/value-jobs/"+jobID)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET value job: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"value_check":{`) {
		t.Fatalf("value job without counts: %s, want no value_check", rec.Body.String())
	}

	counts := database.ValueCheckJobCounts{
		DryRun: true, Processed: 12, Errors: 1,
		Activities: database.ValueCheckMetricCounts{Auto: 3, Hints: 2},
	}
	meta, _ := json.Marshal(map[string]any{"value_check": counts, "internal_cursor": "synthetic"})
	if err := e.h.DB.UpdateBackgroundJobMetadata(e.ctx, jobID, meta); err != nil {
		t.Fatalf("update metadata: %v", err)
	}
	e.exec(`UPDATE background_jobs SET progress_current = 12, progress_total = 40 WHERE id = $1`, jobID)
	rec = e.vcrGet(e.userID, "/api/v1/value-jobs/"+jobID)
	var body struct {
		ID              string                        `json:"id"`
		JobType         string                        `json:"job_type"`
		Status          string                        `json:"status"`
		ProgressCurrent int64                         `json:"progress_current"`
		ProgressTotal   int64                         `json:"progress_total"`
		Error           *string                       `json:"error"`
		ValueCheck      *database.ValueCheckJobCounts `json:"value_check"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
		t.Fatalf("GET value job: %d %s", rec.Code, rec.Body.String())
	}
	if body.ID != jobID || body.JobType != database.JobTypeValueCheck || body.Status != "running" ||
		body.ProgressCurrent != 12 || body.ProgressTotal != 40 || body.Error != nil || body.ValueCheck == nil ||
		!body.ValueCheck.DryRun || body.ValueCheck.Processed != 12 || body.ValueCheck.Activities.Auto != 3 {
		t.Fatalf("value job body %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "internal_cursor") || strings.Contains(rec.Body.String(), "metadata") {
		t.Fatalf("value job body leaks metadata: %s", rec.Body.String())
	}

	other := insertTestUser(t, e.pool)
	if rec := e.vcrGet(other, "/api/v1/value-jobs/"+jobID); rec.Code != http.StatusNotFound {
		t.Fatalf("other user: %d, want 404", rec.Code)
	}
	otherType, ok, err := e.h.DB.InsertLeaseJob(e.ctx, e.userID, database.JobTypeStreamRecompute, nil)
	if err != nil || !ok {
		t.Fatalf("insert stream_recompute job: %t, %v", ok, err)
	}
	if rec := e.vcrGet(e.userID, "/api/v1/value-jobs/"+otherType); rec.Code != http.StatusNotFound {
		t.Fatalf("other job type: %d, want 404", rec.Code)
	}
	if rec := e.vcrGet(e.userID, "/api/v1/value-jobs/not-a-uuid"); rec.Code != http.StatusNotFound {
		t.Fatalf("not a uuid: %d, want 404", rec.Code)
	}
	if rec := e.vcrGet(e.userID, fmt.Sprintf("/api/v1/value-jobs/%s", uuid.NewString())); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown job: %d, want 404", rec.Code)
	}
}
