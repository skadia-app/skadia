package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Tests of the value re-check routes (POST /activities/value-check, GET
// and POST …/cancel of /value-jobs/{id}) on synthetic activities.

func (e *rvtEnv) vcrunRouter() http.Handler {
	r := chi.NewRouter()
	r.Post("/api/v1/activities/value-check", e.h.StartValueCheckRun)
	r.Get("/api/v1/value-jobs/{id}", e.h.GetValueJob)
	r.Post("/api/v1/value-jobs/{id}/cancel", e.h.CancelValueJob)
	return r
}

// vcrunReq sends a request as userID; a string body is sent verbatim.
func (e *rvtEnv) vcrunReq(userID, method, path string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	var buf bytes.Buffer
	switch b := body.(type) {
	case nil:
	case string:
		buf.WriteString(b)
	default:
		if err := json.NewEncoder(&buf).Encode(b); err != nil {
			e.t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rec := httptest.NewRecorder()
	e.vcrunRouter().ServeHTTP(rec, req)
	return rec
}

func (e *rvtEnv) vcrunStart(body any) *httptest.ResponseRecorder {
	return e.vcrunReq(e.userID, http.MethodPost, "/api/v1/activities/value-check", body)
}

// vcrunStarted sends a start request that must start a job for want
// activities; it returns the job id.
func (e *rvtEnv) vcrunStarted(body any, want int64) string {
	e.t.Helper()
	rec := e.vcrunStart(body)
	var resp valueCheckRunResponse
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &resp) != nil || resp.JobID == "" || resp.Activities != want {
		e.t.Fatalf("start %v: %d %s, want 202 for %d activities", body, rec.Code, rec.Body.String(), want)
	}
	return resp.JobID
}

// vcrunJobRow reads a job's phase and run_params.
func (e *rvtEnv) vcrunJobRow(jobID string) (phase *string, p database.ValueCheckJobParams) {
	e.t.Helper()
	var raw []byte
	if err := e.pool.QueryRow(e.ctx, `SELECT phase, run_params FROM background_jobs WHERE id = $1`, jobID).Scan(&phase, &raw); err != nil {
		e.t.Fatalf("load job %s: %v", jobID, err)
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		e.t.Fatal(err)
	}
	return phase, p
}

func (e *rvtEnv) vcrunFinish(jobID, status string) {
	e.t.Helper()
	e.exec(`UPDATE background_jobs SET status = $2, finished_at = NOW(), locked_by = NULL, lease_until = NULL WHERE id = $1`, jobID, status)
}

// vcrunActivity inserts an activity of userID without streams.
func (e *rvtEnv) vcrunActivity(userID, sport, format string, start time.Time) string {
	e.t.Helper()
	id := uuid.NewString()
	e.exec(`INSERT INTO activities (id, user_id, sport_type, started_at, original_file_format) VALUES ($1, $2, $3, $4, $5)`,
		id, userID, sport, start, format)
	return id
}

func (e *rvtEnv) vcrunGet(userID, jobID string) (int, map[string]any) {
	e.t.Helper()
	rec := e.vcrunReq(userID, http.MethodGet, "/api/v1/value-jobs/"+jobID, nil)
	var body map[string]any
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			e.t.Fatalf("decode job: %v (%s)", err, rec.Body.String())
		}
	}
	return rec.Code, body
}

func (e *rvtEnv) vcrunJobCount(userID string) int {
	return e.vtrCount(`SELECT count(*) FROM background_jobs WHERE user_id = $1 AND job_type = $2`, userID, database.JobTypeValueCheck)
}

// Every refused request answers 400 with its code and starts no job.
func TestValueCheckRun_Refused(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	own := e.vcrunActivity(e.userID, "hiking", "fit", rvtStart)
	foreign := e.vcrunActivity(insertTestUser(t, e.pool), "hiking", "fit", rvtStart)
	tooMany := make([]string, database.MaxValueBulkActivityIDs+1)
	for i := range tooMany {
		tooMany[i] = uuid.NewString()
	}
	preview := uuid.NewString()

	cases := []struct {
		name string
		body any
		code string
	}{
		{"no dry_run", map[string]any{"activity_ids": []string{own}}, valueCodeInvalidApplyParams},
		{"ids and filter", map[string]any{"dry_run": true, "activity_ids": []string{own}, "filter": map[string]string{"format": "fit"}}, valueCodeInvalidValueCheckSelection},
		{"empty ids", map[string]any{"dry_run": true, "activity_ids": []string{}}, valueCodeInvalidValueCheckSelection},
		{"malformed id", map[string]any{"dry_run": true, "activity_ids": []string{"not-an-id"}}, valueCodeInvalidValueCheckSelection},
		{"too many ids", map[string]any{"dry_run": true, "activity_ids": tooMany}, valueCodeInvalidValueCheckSelection},
		{"foreign id", map[string]any{"dry_run": true, "activity_ids": []string{own, foreign}}, valueCodeInvalidValueCheckSelection},
		{"unknown id", map[string]any{"dry_run": true, "activity_ids": []string{uuid.NewString()}}, valueCodeInvalidValueCheckSelection},
		{"from_job dry run", map[string]any{"dry_run": true, "from_job": preview}, valueCodeInvalidValueCheckSelection},
		{"from_job with ids", map[string]any{"dry_run": false, "from_job": preview, "activity_ids": []string{own}}, valueCodeInvalidValueCheckSelection},
		{"from_job with filter", map[string]any{"dry_run": false, "from_job": preview, "filter": map[string]string{"format": "fit"}}, valueCodeInvalidValueCheckSelection},
		{"from_job malformed", map[string]any{"dry_run": false, "from_job": "x"}, valueCodeInvalidValueCheckSelection},
		{"from_job unknown", map[string]any{"dry_run": false, "from_job": preview}, valueCodeInvalidValueCheckSelection},
	}
	for _, c := range cases {
		rec := e.vcrunStart(c.body)
		if rec.Code != http.StatusBadRequest || problemCode(t, rec) != c.code {
			t.Errorf("%s: %d %s, want 400 %s", c.name, rec.Code, rec.Body.String(), c.code)
		}
	}
	if rec := e.vcrunStart(`{"dry_run": true,`); rec.Code != http.StatusBadRequest {
		t.Errorf("malformed JSON: %d", rec.Code)
	}
	if n := e.vcrunJobCount(e.userID); n != 0 {
		t.Fatalf("value_check jobs: %d, want none", n)
	}
}

// A start stores the selection (ids sorted, a filter, or all), the origin,
// dry_run and the user in run_params, the preview phase only on dry runs,
// and answers the selection count; an empty selection starts no job.
func TestValueCheckRun_Starts(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	other := insertTestUser(t, e.pool)
	ids := []string{
		e.vcrunActivity(e.userID, "hiking", "fit", rvtStart),
		e.vcrunActivity(e.userID, "cycling", "fit", rvtStart.Add(time.Hour)),
		e.vcrunActivity(e.userID, "cycling", "gpx", rvtStart.Add(2*time.Hour)),
	}
	e.vcrunActivity(other, "cycling", "fit", rvtStart)

	// Ids, sent unsorted and with a duplicate.
	sent := []string{ids[2], ids[0], ids[2]}
	jobID := e.vcrunStarted(map[string]any{"dry_run": true, "activity_ids": sent}, 2)
	phase, p := e.vcrunJobRow(jobID)
	want := []string{ids[0], ids[2]}
	slices.Sort(want)
	if phase == nil || *phase != database.JobPhaseValueCheckPreview || !p.DryRun || p.UserID != e.userID ||
		p.Origin != database.ValueCheckOriginWorkshop || p.Filter != nil || p.DeviceID != "" || !slices.Equal(p.ActivityIDs, want) {
		t.Fatalf("ids job: phase %v params %+v, want preview over %v", phase, p, want)
	}
	e.vcrunFinish(jobID, "completed")

	// Filter: cycling fit after the first start.
	jobID = e.vcrunStarted(map[string]any{"dry_run": false, "filter": map[string]any{
		"sport_types": []string{"cycling"}, "format": "fit", "after": rvtStart.Add(30 * time.Minute)}}, 1)
	phase, p = e.vcrunJobRow(jobID)
	if phase != nil || p.DryRun || p.Origin != database.ValueCheckOriginWorkshop || len(p.ActivityIDs) != 0 || p.Filter == nil ||
		!slices.Equal(p.Filter.SportTypes, []string{"cycling"}) || p.Filter.Format != "fit" || p.Filter.After == nil ||
		!p.Filter.After.Equal(rvtStart.Add(30*time.Minute)) || p.Filter.Before != nil {
		t.Fatalf("filter job: phase %v params %+v", phase, p)
	}
	e.vcrunFinish(jobID, "completed")

	// All: no ids, no filter; an empty filter selects all as well.
	for _, body := range []any{map[string]any{"dry_run": true}, map[string]any{"dry_run": true, "filter": map[string]any{}}} {
		jobID = e.vcrunStarted(body, 3)
		phase, p = e.vcrunJobRow(jobID)
		if phase == nil || !p.DryRun || len(p.ActivityIDs) != 0 || p.Filter != nil || p.Origin != database.ValueCheckOriginWorkshop {
			t.Fatalf("all job %v: phase %v params %+v", body, phase, p)
		}
		e.vcrunFinish(jobID, "completed")
	}

	before := e.vcrunJobCount(e.userID)
	rec := e.vcrunStart(map[string]any{"dry_run": true, "filter": map[string]string{"format": "tcx"}})
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"job_id":"","activities":0}` {
		t.Fatalf("empty selection: %d %s", rec.Code, rec.Body.String())
	}
	if n := e.vcrunJobCount(e.userID); n != before {
		t.Fatalf("empty selection inserted a job: %d → %d", before, n)
	}
}

// from_job copies the selection of the user's completed Workshop preview
// into a real run and refuses every other job.
func TestValueCheckRun_FromJob(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	other := insertTestUser(t, e.pool)
	t.Cleanup(func() { _, _ = e.pool.Exec(e.ctx, `DELETE FROM background_jobs WHERE user_id = $1`, other) })
	e.vcrunActivity(e.userID, "cycling", "fit", rvtStart)
	e.vcrunActivity(e.userID, "hiking", "fit", rvtStart)
	e.vcrunActivity(other, "cycling", "fit", rvtStart)
	refused := func(name, jobID string) {
		t.Helper()
		rec := e.vcrunStart(map[string]any{"dry_run": false, "from_job": jobID})
		if rec.Code != http.StatusBadRequest || problemCode(t, rec) != valueCodeInvalidValueCheckSelection {
			t.Fatalf("%s: %d %s, want 400 %s", name, rec.Code, rec.Body.String(), valueCodeInvalidValueCheckSelection)
		}
	}

	preview := e.vcrunStarted(map[string]any{"dry_run": true, "filter": map[string]any{"sport_types": []string{"cycling"}}}, 1)
	refused("running preview", preview)
	e.vcrunFinish(preview, "completed")

	// The page's filter changed since: the real run still covers the
	// preview's selection.
	real := e.vcrunStarted(map[string]any{"dry_run": false, "from_job": preview}, 1)
	phase, p := e.vcrunJobRow(real)
	if phase != nil || p.DryRun || p.Origin != database.ValueCheckOriginWorkshop || p.Filter == nil ||
		!slices.Equal(p.Filter.SportTypes, []string{"cycling"}) || len(p.ActivityIDs) != 0 {
		t.Fatalf("real run: phase %v params %+v", phase, p)
	}
	e.vcrunFinish(real, "completed")
	refused("real run", real)

	failed := e.vcrunStarted(map[string]any{"dry_run": true}, 2)
	e.vcrunFinish(failed, "failed")
	refused("failed preview", failed)

	deviceParams, _ := json.Marshal(database.ValueCheckJobParams{UserID: e.userID, Origin: database.ValueCheckOriginDeviceRule,
		DeviceID: uuid.NewString(), ActivityIDs: []string{uuid.NewString()}, DryRun: true})
	devicePreview, ok, err := e.h.DB.InsertLeaseJob(e.ctx, e.userID, database.JobTypeValueCheck, deviceParams)
	if err != nil || !ok {
		t.Fatalf("insert device preview: %t, %v", ok, err)
	}
	e.vcrunFinish(devicePreview, "completed")
	refused("device rule preview", devicePreview)

	foreignParams, _ := json.Marshal(database.ValueCheckJobParams{UserID: other, Origin: database.ValueCheckOriginWorkshop, DryRun: true})
	foreignPreview, ok, err := e.h.DB.InsertLeaseJob(e.ctx, other, database.JobTypeValueCheck, foreignParams)
	if err != nil || !ok {
		t.Fatalf("insert foreign preview: %t, %v", ok, err)
	}
	e.vcrunFinish(foreignPreview, "completed")
	refused("other user's preview", foreignPreview)

	bulk, ok, err := e.h.DB.InsertLeaseJob(e.ctx, e.userID, database.JobTypeValueBulk, []byte(`{"dry_run": true, "origin": "workshop"}`))
	if err != nil || !ok {
		t.Fatalf("insert bulk job: %t, %v", ok, err)
	}
	e.vcrunFinish(bulk, "completed")
	refused("bulk job", bulk)
}

// A running device rule apply holds the user's value_check slot: the
// re-check answers 409 with its id.
func TestValueCheckRun_ConflictWithDeviceRuleApply(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	dev := e.dvrDevice(e.userID, "recorder")
	e.dvrBareActivity(dev, 0)
	rec := e.dvrReq(e.userID, http.MethodPost, dvrPath(dev, "/apply"), map[string]bool{"dry_run": true})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body.String())
	}
	apply := dvrDecodeApply(t, rec).JobID
	_, p := e.vcrunJobRow(apply)
	if p.Origin != database.ValueCheckOriginDeviceRule || p.DeviceID != dev {
		t.Fatalf("apply params %+v, want origin device_rule with device %s", p, dev)
	}

	rec = e.vcrunStart(map[string]any{"dry_run": true})
	if rec.Code != http.StatusConflict || problemCode(t, rec) != valueCodeValueCheckRunning {
		t.Fatalf("re-check: %d %s, want 409 %s", rec.Code, rec.Body.String(), valueCodeValueCheckRunning)
	}
	if got := dvrDecodeApply(t, rec).JobID; got != apply {
		t.Fatalf("409 job_id %q, want %q", got, apply)
	}
	if n := e.vcrunJobCount(e.userID); n != 1 {
		t.Fatalf("value_check jobs: %d, want 1", n)
	}
}

// A running job that completes between the refused insert and the lookup
// of its id: the re-check inserts again and starts.
func TestValueCheckRun_RunningJobCompletes(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	e.vcrunActivity(e.userID, "hiking", "fit", rvtStart)
	running, ok, err := e.h.DB.InsertLeaseJob(e.ctx, e.userID, database.JobTypeValueCheck, nil)
	if err != nil || !ok {
		t.Fatalf("insert running job: %t, %v", ok, err)
	}
	calls := 0
	valueCheckBeforeRunningLookup = func() {
		calls++
		e.vcrunFinish(running, "completed")
	}
	t.Cleanup(func() { valueCheckBeforeRunningLookup = nil })

	jobID := e.vcrunStarted(map[string]any{"dry_run": true}, 1)
	if calls != 1 || jobID == running {
		t.Fatalf("job %s after %d lookups, want a new job", jobID, calls)
	}
}

// GET /value-jobs/{id} describes the run before its first batch, never
// with an id list; a value_bulk job shows its action.
func TestValueJobs_RunDetails(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	a := e.vcrunActivity(e.userID, "cycling", "fit", rvtStart)
	b := e.vcrunActivity(e.userID, "hiking", "gpx", rvtStart)

	jobID := e.vcrunStarted(map[string]any{"dry_run": true, "activity_ids": []string{a, b}}, 2)
	rec := e.vcrunReq(e.userID, http.MethodGet, "/api/v1/value-jobs/"+jobID, nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), a) || strings.Contains(rec.Body.String(), "activity_ids") {
		t.Fatalf("ids job: %d %s, want no id list", rec.Code, rec.Body.String())
	}
	_, body := e.vcrunGet(e.userID, jobID)
	sel, _ := body["selection"].(map[string]any)
	if body["dry_run"] != true || body["origin"] != "workshop" || sel["kind"] != "ids" || sel["activities"] != float64(2) ||
		body["device_id"] != nil || body["value_check"] != nil || body["status"] != "running" || body["cancel_requested"] != nil {
		t.Fatalf("ids job body %v", body)
	}
	e.vcrunFinish(jobID, "completed")

	jobID = e.vcrunStarted(map[string]any{"dry_run": false, "filter": map[string]any{"format": "gpx"}}, 1)
	_, body = e.vcrunGet(e.userID, jobID)
	sel, _ = body["selection"].(map[string]any)
	filter, _ := sel["filter"].(map[string]any)
	if body["dry_run"] != false || sel["kind"] != "filter" || filter["format"] != "gpx" || sel["activities"] != nil {
		t.Fatalf("filter job body %v", body)
	}
	e.vcrunFinish(jobID, "completed")

	jobID = e.vcrunStarted(map[string]any{"dry_run": true}, 2)
	_, body = e.vcrunGet(e.userID, jobID)
	sel, _ = body["selection"].(map[string]any)
	if sel["kind"] != "all" || sel["filter"] != nil {
		t.Fatalf("all job body %v", body)
	}
	e.vcrunFinish(jobID, "completed")

	dev := e.dvrDevice(e.userID, "recorder")
	e.exec(`UPDATE activities SET recording_device_id = $1 WHERE id = $2`, dev, a)
	rec = e.dvrReq(e.userID, http.MethodPost, dvrPath(dev, "/apply"), map[string]bool{"dry_run": false})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body.String())
	}
	jobID = dvrDecodeApply(t, rec).JobID
	_, body = e.vcrunGet(e.userID, jobID)
	sel, _ = body["selection"].(map[string]any)
	if body["origin"] != "device_rule" || body["device_id"] != dev || body["dry_run"] != false || sel["kind"] != "ids" || sel["activities"] != float64(1) {
		t.Fatalf("device rule job body %v", body)
	}
	e.vcrunFinish(jobID, "completed")

	// Re-checks the server schedules itself (a device merge) are no
	// value_check jobs any more: they run from the derived recompute queue
	// (TestValueRecheck_* in the database package).

	bulkParams, _ := json.Marshal(database.ValueBulkJobParams{UserID: e.userID, Action: database.ValueBulkIgnore,
		Metrics: []valuecheck.Metric{valuecheck.MetricDistance}, ActivityIDs: []string{a}})
	bulk, ok, err := e.h.DB.InsertLeaseJob(e.ctx, e.userID, database.JobTypeValueBulk, bulkParams)
	if err != nil || !ok {
		t.Fatalf("insert bulk job: %t, %v", ok, err)
	}
	rec = e.vcrunReq(e.userID, http.MethodGet, "/api/v1/value-jobs/"+bulk, nil)
	if strings.Contains(rec.Body.String(), a) {
		t.Fatalf("bulk job lists ids: %s", rec.Body.String())
	}
	_, body = e.vcrunGet(e.userID, bulk)
	if body["action"] != "ignore" || body["dry_run"] != nil || body["origin"] != nil || body["selection"] != nil {
		t.Fatalf("bulk job body %v", body)
	}
}

// Cancel: an unclaimed job ends at once, a claimed one is asked to stop;
// other users' jobs and malformed ids are 404; a finished job is 409 with
// its status; a value_bulk or value_transition job is 409
// value_job_not_cancellable and keeps running.
func TestValueJobs_Cancel(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	other := insertTestUser(t, e.pool)
	t.Cleanup(func() { _, _ = e.pool.Exec(e.ctx, `DELETE FROM background_jobs WHERE user_id = $1`, other) })
	e.vcrunActivity(e.userID, "hiking", "fit", rvtStart)
	cancel := func(userID, jobID string) *httptest.ResponseRecorder {
		return e.vcrunReq(userID, http.MethodPost, "/api/v1/value-jobs/"+jobID+"/cancel", nil)
	}

	idle := e.vcrunStarted(map[string]any{"dry_run": true}, 1)
	if rec := cancel(other, idle); rec.Code != http.StatusNotFound {
		t.Fatalf("other user's cancel: %d %s", rec.Code, rec.Body.String())
	}
	rec := cancel(e.userID, idle)
	var body valueJobResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Status != "cancelled" || body.CancelRequested ||
		body.Origin != database.ValueCheckOriginWorkshop {
		t.Fatalf("cancel idle: %d %s", rec.Code, rec.Body.String())
	}

	held := e.vcrunStarted(map[string]any{"dry_run": true}, 1)
	worker := "test-worker/" + uuid.NewString()
	job, err := e.h.DB.ClaimUserLeaseJob(e.ctx, worker, e.userID, []string{database.JobTypeValueCheck}, time.Minute)
	if err != nil || job == nil || job.ID != held {
		t.Fatalf("claim = %+v, %v; want %s", job, err, held)
	}
	rec = cancel(e.userID, held)
	body = valueJobResponse{}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Status != "running" || !body.CancelRequested {
		t.Fatalf("cancel held: %d %s, want running with cancel_requested", rec.Code, rec.Body.String())
	}
	if _, got := e.vcrunGet(e.userID, held); got["cancel_requested"] != true {
		t.Fatalf("GET after cancel request: %v", got)
	}
	// The worker stops before its next activity and ends the job cancelled.
	if err := e.h.DB.RunValueCheckJob(e.ctx, job, worker, time.Minute); err != nil {
		t.Fatalf("run cancelled job: %v", err)
	}
	if _, got := e.vcrunGet(e.userID, held); got["status"] != "cancelled" || got["cancel_requested"] != nil {
		t.Fatalf("GET after the worker stopped: %v", got)
	}
	rec = cancel(e.userID, held)
	var problem struct {
		Code      string `json:"code"`
		JobID     string `json:"job_id"`
		JobStatus string `json:"job_status"`
	}
	if rec.Code != http.StatusConflict || json.Unmarshal(rec.Body.Bytes(), &problem) != nil ||
		problem.Code != valueCodeValueJobNotRunning || problem.JobID != held || problem.JobStatus != "cancelled" {
		t.Fatalf("cancel finished: %d %s", rec.Code, rec.Body.String())
	}

	done := e.vcrunStarted(map[string]any{"dry_run": false}, 1)
	e.vcrunFinish(done, "completed")
	rec = cancel(e.userID, done)
	if rec.Code != http.StatusConflict || json.Unmarshal(rec.Body.Bytes(), &problem) != nil || problem.JobStatus != "completed" {
		t.Fatalf("cancel completed: %d %s", rec.Code, rec.Body.String())
	}

	bulk, ok, err := e.h.DB.InsertLeaseJob(e.ctx, e.userID, database.JobTypeValueBulk, []byte(`{}`))
	if err != nil || !ok {
		t.Fatalf("insert bulk job: %t, %v", ok, err)
	}
	// A value_bulk or value_transition job exists but is never cancelled.
	transition, ok, err := e.h.DB.InsertLeaseJob(e.ctx, e.userID, database.JobTypeValueTransition, []byte(`{}`))
	if err != nil || !ok {
		t.Fatalf("insert transition job: %t, %v", ok, err)
	}
	for _, id := range []string{bulk, transition} {
		rec := cancel(e.userID, id)
		if rec.Code != http.StatusConflict || json.Unmarshal(rec.Body.Bytes(), &problem) != nil ||
			problem.Code != valueCodeValueJobNotCancellable || problem.JobID != id {
			t.Fatalf("cancel %s: %d %s, want 409 %s", id, rec.Code, rec.Body.String(), valueCodeValueJobNotCancellable)
		}
	}
	// The 202 job id of a value transition resolves: status only.
	if code, got := e.vcrunGet(e.userID, transition); code != http.StatusOK || got["job_type"] != database.JobTypeValueTransition ||
		got["status"] != "running" || got["value_check"] != nil || got["value_bulk"] != nil {
		t.Fatalf("GET transition job: %d %v", code, got)
	}
	for _, id := range []string{"not-an-id", uuid.NewString()} {
		if rec := cancel(e.userID, id); rec.Code != http.StatusNotFound {
			t.Fatalf("cancel %s: %d %s, want 404", id, rec.Code, rec.Body.String())
		}
	}
	if rec := cancel(other, bulk); rec.Code != http.StatusNotFound {
		t.Fatalf("cancel another user's bulk job: %d, want 404", rec.Code)
	}
	var status string
	for _, id := range []string{bulk, transition} {
		if err := e.pool.QueryRow(e.ctx, `SELECT status FROM background_jobs WHERE id = $1`, id).Scan(&status); err != nil || status != "running" {
			t.Fatalf("job %s status %q, %v; want running", id, status, err)
		}
	}
}

// The start and cancel routes answer 429 once the burst is used up, with
// the limits the router sets.
func TestValueCheckRun_RateLimits(t *testing.T) {
	rl := middleware.NewRateLimiter(t.Context())
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) })
	r := chi.NewRouter()
	r.With(middleware.RateLimitPerUser(rl, "value-check-start:", 10.0/60, 3)).Post("/api/v1/activities/value-check", ok)
	r.With(middleware.RateLimitPerUser(rl, "value-job-cancel:", 20.0/60, 5)).Post("/api/v1/value-jobs/{id}/cancel", ok)
	send := func(userID, path string) int {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec.Code
	}
	user, other := uuid.NewString(), uuid.NewString()
	for _, c := range []struct {
		path  string
		burst int
	}{{"/api/v1/activities/value-check", 3}, {"/api/v1/value-jobs/" + uuid.NewString() + "/cancel", 5}} {
		for i := range c.burst {
			if code := send(user, c.path); code != http.StatusAccepted {
				t.Fatalf("%s request %d: %d", c.path, i+1, code)
			}
		}
		if code := send(user, c.path); code != http.StatusTooManyRequests {
			t.Fatalf("%s after the burst: %d, want 429", c.path, code)
		}
		if code := send(other, c.path); code != http.StatusAccepted {
			t.Fatalf("%s other user: %d, want the own limit", c.path, code)
		}
	}
}

// The admin bulk recompute keeps refusing the value_check scope: the user
// route above is the only way to start a re-check.
func TestRecomputeAll_RefusesValueCheckScope(t *testing.T) {
	h := &Handler{}
	body := `{"scope": ["value_check"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/activities/recompute-all", strings.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uuid.NewString()))
	rec := httptest.NewRecorder()
	h.RecomputeAllActivities(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("recompute-all value_check: %d %s, want 400", rec.Code, rec.Body.String())
	}
}

// A re-check started through the route and run like the server's worker:
// the preview counts the device rule decision and writes nothing; the
// real run confirmed with from_job writes it.
func TestValueCheckRun_PreviewThenConfirm(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	hinted, _ := e.activity(rvtFIT(t, rvtRound(total*1.15)))
	plain, _ := e.activity(rvtFIT(t, rvtRound(total)))
	dev := e.dvrDevice(e.userID, "recorder")
	e.exec(`UPDATE activities SET recording_device_id = $1 WHERE id = $2`, dev, hinted)
	if rec := e.dvrReq(e.userID, http.MethodPut, dvrPath(dev, "/distance"), map[string]string{"policy": "strict"}); rec.Code != http.StatusOK {
		t.Fatalf("PUT rule: %d %s", rec.Code, rec.Body.String())
	}
	run := func(jobID string) {
		t.Helper()
		worker := "test-worker/" + uuid.NewString()
		job, err := e.h.DB.ClaimUserLeaseJob(e.ctx, worker, e.userID, []string{database.JobTypeValueCheck}, time.Minute)
		if err != nil || job == nil || job.ID != jobID {
			t.Fatalf("claim = %+v, %v; want job %s", job, err, jobID)
		}
		if err := e.h.DB.RunValueCheckJob(e.ctx, job, worker, time.Minute); err != nil {
			t.Fatalf("run value_check job: %v", err)
		}
	}
	counts := func(jobID string) database.ValueCheckJobCounts {
		t.Helper()
		rec := e.vcrunReq(e.userID, http.MethodGet, "/api/v1/value-jobs/"+jobID, nil)
		var body valueJobResponse
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Status != "completed" || body.ValueCheck == nil {
			t.Fatalf("GET job: %d %s", rec.Code, rec.Body.String())
		}
		return *body.ValueCheck
	}

	preview := e.vcrunStarted(map[string]any{"dry_run": true, "activity_ids": []string{hinted, plain}}, 2)
	run(preview)
	c := counts(preview)
	if !c.DryRun || c.Processed != 2 || c.Errors != 0 || c.Activities.DeviceRule != 1 || c.Changed != 1 {
		t.Fatalf("preview counts %+v", c)
	}
	if r, _ := e.row(hinted, valuecheck.MetricDistance); rvtStr(r.Origin) == string(valuecheck.OriginDeviceRule) {
		t.Fatal("the preview wrote a decision")
	}

	confirm := e.vcrunStarted(map[string]any{"dry_run": false, "from_job": preview}, 2)
	run(confirm)
	c = counts(confirm)
	if c.DryRun || c.Processed != 2 || c.Errors != 0 || c.Activities.DeviceRule != 1 || c.Changed != 1 {
		t.Fatalf("real run counts %+v", c)
	}
	r, ok := e.row(hinted, valuecheck.MetricDistance)
	if !ok || rvtStr(r.Origin) != string(valuecheck.OriginDeviceRule) || rvtStr(r.Source) != string(valuecheck.SourceGPS) {
		t.Fatalf("hinted decision %s/%s, want device_rule/gps", rvtStr(r.Origin), rvtStr(r.Source))
	}
	if r, ok := e.row(plain, valuecheck.MetricDistance); ok && r.Origin != nil {
		t.Fatalf("plain activity got a decision %s/%s", rvtStr(r.Origin), rvtStr(r.Source))
	}
}
