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

// Tests of the device value rules API (GET/PUT/DELETE …/value-rules,
// POST …/value-rules/apply) on synthetic devices and activities.

func (e *rvtEnv) dvrRouter() http.Handler {
	r := chi.NewRouter()
	r.Get("/api/v1/hardware/{id}/value-rules", e.h.ListDeviceValueRules)
	r.Post("/api/v1/hardware/{id}/value-rules/apply", e.h.ApplyDeviceValueRules)
	r.Put("/api/v1/hardware/{id}/value-rules/{metric}", e.h.PutDeviceValueRule)
	r.Delete("/api/v1/hardware/{id}/value-rules/{metric}", e.h.DeleteDeviceValueRule)
	return r
}

// dvrReq sends a request as userID; body nil sends no body, a string is
// sent verbatim.
func (e *rvtEnv) dvrReq(userID, method, path string, body any) *httptest.ResponseRecorder {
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
	e.dvrRouter().ServeHTTP(rec, req)
	return rec
}

// dvrDevice inserts a synthetic device of the given type for userID (a
// unique product name: names are unique per user and type).
func (e *rvtEnv) dvrDevice(userID, deviceType string) string {
	e.t.Helper()
	var id string
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO devices (user_id, type, product_name) VALUES ($1, $2, $3)
		RETURNING id::text`, userID, deviceType, "Synthetic Unit "+uuid.NewString()[:8]).Scan(&id); err != nil {
		e.t.Fatalf("insert device: %v", err)
	}
	return id
}

// dvrBareActivity inserts an activity of the user recorded with deviceID.
func (e *rvtEnv) dvrBareActivity(deviceID string, offset time.Duration) string {
	e.t.Helper()
	id := uuid.NewString()
	e.exec(`INSERT INTO activities (id, user_id, sport_type, started_at, recording_device_id) VALUES ($1, $2, 'hiking', $3, $4)`,
		id, e.userID, rvtStart.Add(offset), deviceID)
	return id
}

func dvrPath(deviceID string, rest ...string) string {
	return "/api/v1/hardware/" + deviceID + "/value-rules" + strings.Join(rest, "")
}

type dvrApplyBody struct {
	JobID      string `json:"job_id"`
	Activities int    `json:"activities"`
}

func dvrDecodeApply(t *testing.T, rec *httptest.ResponseRecorder) dvrApplyBody {
	t.Helper()
	var b dvrApplyBody
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatalf("decode apply body %s: %v", rec.Body.String(), err)
	}
	return b
}

func (e *rvtEnv) dvrValueCheckJobs() int {
	return e.vtrCount(`SELECT count(*) FROM background_jobs WHERE user_id = $1 AND job_type = $2`,
		e.userID, database.JobTypeValueCheck)
}

// Create, replace, list and delete rules; firmware stays null; invalid
// metric and policy are refused.
func TestDeviceValueRules_CRUD(t *testing.T) {
	e := newRVTEnv(t)
	dev := e.dvrDevice(e.userID, "recorder")

	rec := e.dvrReq(e.userID, http.MethodGet, dvrPath(dev), nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"rules":[]}` {
		t.Fatalf("GET empty: %d %s", rec.Code, rec.Body.String())
	}

	rec = e.dvrReq(e.userID, http.MethodPut, dvrPath(dev, "/distance"), map[string]string{"policy": "strict"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"firmware":null`) {
		t.Fatalf("PUT distance strict: %d %s", rec.Code, rec.Body.String())
	}
	var created database.DeviceValueRule
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Metric != valuecheck.MetricDistance || created.Policy != "strict" || created.Firmware != nil || created.CreatedAt.IsZero() {
		t.Fatalf("created rule %+v", created)
	}

	// Upsert replaces the policy of the same metric.
	rec = e.dvrReq(e.userID, http.MethodPut, dvrPath(dev, "/distance"), map[string]string{"policy": "trust"})
	var replaced database.DeviceValueRule
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &replaced) != nil || replaced.Policy != "trust" ||
		!replaced.CreatedAt.Equal(created.CreatedAt) {
		t.Fatalf("PUT distance trust: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.dvrReq(e.userID, http.MethodPut, dvrPath(dev, "/elevation"), map[string]string{"policy": "strict"}); rec.Code != http.StatusOK {
		t.Fatalf("PUT elevation: %d %s", rec.Code, rec.Body.String())
	}

	rec = e.dvrReq(e.userID, http.MethodGet, dvrPath(dev), nil)
	var list struct {
		Rules []database.DeviceValueRule `json:"rules"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil || len(list.Rules) != 2 ||
		list.Rules[0].Metric != valuecheck.MetricDistance || list.Rules[0].Policy != "trust" ||
		list.Rules[1].Metric != valuecheck.MetricElevation || list.Rules[1].Policy != "strict" {
		t.Fatalf("GET rules: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Count(rec.Body.String(), `"firmware":null`) != 2 {
		t.Fatalf("GET rules firmware: %s", rec.Body.String())
	}

	for _, tc := range []struct {
		method, path string
		body         any
		code         string
	}{
		{http.MethodPut, dvrPath(dev, "/speed"), map[string]string{"policy": "strict"}, valueCodeInvalidMetric},
		{http.MethodDelete, dvrPath(dev, "/speed"), nil, valueCodeInvalidMetric},
		{http.MethodPut, dvrPath(dev, "/distance"), map[string]string{"policy": "auto"}, valueCodeInvalidPolicy},
		{http.MethodPut, dvrPath(dev, "/distance"), map[string]string{}, valueCodeInvalidPolicy},
	} {
		rec := e.dvrReq(e.userID, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusBadRequest || problemCode(t, rec) != tc.code {
			t.Fatalf("%s %s: %d %s, want 400 %s", tc.method, tc.path, rec.Code, rec.Body.String(), tc.code)
		}
	}
	if rec := e.dvrReq(e.userID, http.MethodPut, dvrPath(dev, "/distance"), "{"); rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT malformed JSON: %d", rec.Code)
	}

	if rec := e.dvrReq(e.userID, http.MethodDelete, dvrPath(dev, "/distance"), nil); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.dvrReq(e.userID, http.MethodDelete, dvrPath(dev, "/distance"), nil); rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE again: %d, want 404", rec.Code)
	}
	if rules, err := e.h.DB.ListDeviceValueRules(e.ctx, e.userID, dev); err != nil || len(rules) != 1 ||
		rules[0].Metric != valuecheck.MetricElevation {
		t.Fatalf("rules after delete: %+v, %v", rules, err)
	}
}

// Another user's device, an unknown id and a malformed id are 404 on every
// route; a sensor is 422 value_rules_recorder_only. Nothing is written.
func TestDeviceValueRules_OwnershipAndRecorderOnly(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	other := insertTestUser(t, e.pool)
	foreign := e.dvrDevice(other, "recorder")
	e.exec(`INSERT INTO device_value_rules (user_id, device_id, metric, policy) VALUES ($1, $2, 'distance', 'strict')`,
		other, foreign)
	sensor := e.dvrDevice(e.userID, "sensor")

	routes := func(dev string) []struct {
		method, path string
		body         any
	} {
		return []struct {
			method, path string
			body         any
		}{
			{http.MethodGet, dvrPath(dev), nil},
			{http.MethodPut, dvrPath(dev, "/distance"), map[string]string{"policy": "trust"}},
			{http.MethodDelete, dvrPath(dev, "/distance"), nil},
			{http.MethodPost, dvrPath(dev, "/apply"), map[string]bool{"dry_run": true}},
		}
	}
	for _, dev := range []string{foreign, uuid.NewString(), "not-a-uuid"} {
		for _, rt := range routes(dev) {
			if rec := e.dvrReq(e.userID, rt.method, rt.path, rt.body); rec.Code != http.StatusNotFound {
				t.Fatalf("%s %s: %d %s, want 404", rt.method, rt.path, rec.Code, rec.Body.String())
			}
		}
	}
	for _, rt := range routes(sensor) {
		rec := e.dvrReq(e.userID, rt.method, rt.path, rt.body)
		if rec.Code != http.StatusUnprocessableEntity || problemCode(t, rec) != valueCodeRulesRecorderOnly {
			t.Fatalf("sensor %s %s: %d %s, want 422 %s", rt.method, rt.path, rec.Code, rec.Body.String(), valueCodeRulesRecorderOnly)
		}
	}
	rules, err := e.h.DB.ListDeviceValueRules(e.ctx, other, foreign)
	if err != nil || len(rules) != 1 || rules[0].Policy != "strict" {
		t.Fatalf("foreign rules changed: %+v, %v", rules, err)
	}
	if n := e.vtrCount(`SELECT count(*) FROM device_value_rules WHERE device_id = $1`, sensor); n != 0 {
		t.Fatalf("sensor rules: %d", n)
	}
	if n := e.dvrValueCheckJobs(); n != 0 {
		t.Fatalf("value_check jobs: %d, want none", n)
	}
}

// A dry-run apply starts a value_check job over exactly the device's
// activities; a second apply while it runs gets 409 with its id; a device
// without activities starts no job.
func TestDeviceValueRules_ApplyDryRun(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	dev := e.dvrDevice(e.userID, "recorder")
	otherDev := e.dvrDevice(e.userID, "recorder")
	empty := e.dvrDevice(e.userID, "recorder")
	want := []string{e.dvrBareActivity(dev, 0), e.dvrBareActivity(dev, time.Hour)}
	slices.Sort(want)
	e.dvrBareActivity(otherDev, 2*time.Hour)
	// Another user's activity on no device of this user.
	e.exec(`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'hiking', $3)`,
		uuid.NewString(), insertTestUser(t, e.pool), rvtStart)

	if rec := e.dvrReq(e.userID, http.MethodPost, dvrPath(dev, "/apply"), map[string]string{}); rec.Code != http.StatusBadRequest ||
		problemCode(t, rec) != valueCodeInvalidApplyParams {
		t.Fatalf("apply without dry_run: %d %s", rec.Code, rec.Body.String())
	}

	rec := e.dvrReq(e.userID, http.MethodPost, dvrPath(dev, "/apply"), map[string]bool{"dry_run": true})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body.String())
	}
	body := dvrDecodeApply(t, rec)
	if body.JobID == "" || body.Activities != 2 {
		t.Fatalf("apply body %+v", body)
	}
	var jobType, status string
	var phase *string
	var raw []byte
	if err := e.pool.QueryRow(e.ctx, `SELECT job_type, status, phase, run_params FROM background_jobs WHERE id = $1 AND user_id = $2`,
		body.JobID, e.userID).Scan(&jobType, &status, &phase, &raw); err != nil {
		t.Fatalf("load job: %v", err)
	}
	var params database.ValueCheckJobParams
	if err := json.Unmarshal(raw, &params); err != nil {
		t.Fatal(err)
	}
	if jobType != database.JobTypeValueCheck || status != "running" || !params.DryRun || params.UserID != e.userID ||
		!slices.Equal(params.ActivityIDs, want) || params.Origin != database.ValueCheckOriginDeviceRule || params.DeviceID != dev ||
		phase == nil || *phase != database.JobPhaseValueCheckPreview {
		t.Fatalf("job %s %s phase %v params %+v, want dry-run value_check over %v", jobType, status, phase, params, want)
	}

	rec = e.dvrReq(e.userID, http.MethodPost, dvrPath(otherDev, "/apply"), map[string]bool{"dry_run": false})
	if rec.Code != http.StatusConflict || problemCode(t, rec) != valueCodeValueCheckRunning {
		t.Fatalf("second apply: %d %s, want 409 %s", rec.Code, rec.Body.String(), valueCodeValueCheckRunning)
	}
	if got := dvrDecodeApply(t, rec).JobID; got != body.JobID {
		t.Fatalf("409 job_id %q, want %q", got, body.JobID)
	}

	rec = e.dvrReq(e.userID, http.MethodPost, dvrPath(empty, "/apply"), map[string]bool{"dry_run": true})
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"job_id":"","activities":0}` {
		t.Fatalf("apply without activities: %d %s", rec.Code, rec.Body.String())
	}
	if n := e.dvrValueCheckJobs(); n != 1 {
		t.Fatalf("value_check jobs: %d, want 1", n)
	}
}

// A running job that completes between the refused insert and the lookup
// of its id: the second insert starts a new job.
func TestDeviceValueRules_ApplyRunningJobCompletes(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	dev := e.dvrDevice(e.userID, "recorder")
	e.dvrBareActivity(dev, 0)
	running, ok, err := e.h.DB.InsertLeaseJob(e.ctx, e.userID, database.JobTypeValueCheck, nil)
	if err != nil || !ok {
		t.Fatalf("insert running job: %t, %v", ok, err)
	}
	calls := 0
	valueCheckBeforeRunningLookup = func() {
		calls++
		e.exec(`UPDATE background_jobs SET status = 'completed', finished_at = NOW() WHERE id = $1`, running)
	}
	t.Cleanup(func() { valueCheckBeforeRunningLookup = nil })

	rec := e.dvrReq(e.userID, http.MethodPost, dvrPath(dev, "/apply"), map[string]bool{"dry_run": true})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body.String())
	}
	body := dvrDecodeApply(t, rec)
	if calls != 1 || body.JobID == "" || body.JobID == running || body.Activities != 1 {
		t.Fatalf("apply body %+v after %d lookups, want a new job", body, calls)
	}
	if id, err := e.h.DB.GetRunningBackgroundJobID(e.ctx, e.userID, database.JobTypeValueCheck); err != nil || id != body.JobID {
		t.Fatalf("running job %q, %v; want %q", id, err, body.JobID)
	}
}

// A strict distance rule applied (not a dry run) turns the notable hint of
// one of the device's activities into a device_rule gps decision; the
// user decision of the other activity stays.
func TestDeviceValueRules_ApplyStrictRule(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	hinted, _ := e.activity(rvtFIT(t, rvtRound(total*1.15)))
	decided, _ := e.activity(rvtFIT(t, rvtRound(total*1.15)))
	dev := e.dvrDevice(e.userID, "recorder")
	e.exec(`UPDATE activities SET recording_device_id = $1 WHERE id = ANY($2::uuid[])`, dev, []string{hinted, decided})

	if d := e.vcrValueCheck(hinted).Distance; rvtStr(d.Verdict) != string(valuecheck.VerdictNotable) ||
		d.Suggested == nil || d.Suggested.Source != valuecheck.SourceGPS {
		t.Fatalf("setup: distance verdict %s suggested %+v, want a notable hint suggesting gps", rvtStr(d.Verdict), d.Suggested)
	}
	if rec := e.putDecision(decided, valuecheck.MetricDistance, "", map[string]string{"source": "file"}); rec.Code != http.StatusOK {
		t.Fatalf("user decision: %d %s", rec.Code, rec.Body.String())
	}
	userRow, _ := e.row(decided, valuecheck.MetricDistance)
	if rvtStr(userRow.Origin) != string(valuecheck.OriginUser) {
		t.Fatalf("setup: decided origin %s", rvtStr(userRow.Origin))
	}

	if rec := e.dvrReq(e.userID, http.MethodPut, dvrPath(dev, "/distance"), map[string]string{"policy": "strict"}); rec.Code != http.StatusOK {
		t.Fatalf("PUT rule: %d %s", rec.Code, rec.Body.String())
	}
	// The rule alone changes no decision.
	if r, _ := e.row(hinted, valuecheck.MetricDistance); rvtStr(r.Origin) == string(valuecheck.OriginDeviceRule) {
		t.Fatal("rule changed a decision before apply")
	}

	rec := e.dvrReq(e.userID, http.MethodPost, dvrPath(dev, "/apply"), map[string]bool{"dry_run": false})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body.String())
	}
	body := dvrDecodeApply(t, rec)
	worker := "test-worker/" + uuid.NewString()
	job, err := e.h.DB.ClaimUserLeaseJob(e.ctx, worker, e.userID, []string{database.JobTypeValueCheck}, time.Minute)
	if err != nil || job == nil || job.ID != body.JobID {
		t.Fatalf("claim = %+v, %v; want job %s", job, err, body.JobID)
	}
	if err := e.h.DB.RunValueCheckJob(e.ctx, job, worker, time.Minute); err != nil {
		t.Fatalf("run value_check job: %v", err)
	}
	var status string
	if err := e.pool.QueryRow(e.ctx, `SELECT status FROM background_jobs WHERE id = $1`, job.ID).Scan(&status); err != nil || status != "completed" {
		t.Fatalf("job status %q, %v", status, err)
	}

	r, ok := e.row(hinted, valuecheck.MetricDistance)
	if !ok || rvtStr(r.Origin) != string(valuecheck.OriginDeviceRule) || rvtStr(r.Source) != string(valuecheck.SourceGPS) {
		t.Fatalf("hinted decision %s/%s, want device_rule/gps", rvtStr(r.Origin), rvtStr(r.Source))
	}
	after, _ := e.row(decided, valuecheck.MetricDistance)
	if rvtStr(after.Origin) != string(valuecheck.OriginUser) || rvtStr(after.Source) != rvtStr(userRow.Source) ||
		after.Version != userRow.Version {
		t.Fatalf("user decision changed: %+v → %+v", userRow, after)
	}
}
