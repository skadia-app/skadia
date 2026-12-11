package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/untyped/mesgnum"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Tests of the bulk value actions (POST /activities/value-decisions/bulk
// and the value_bulk job) on the synthetic hike of
// recompute_value_totals_test.go.

func (e *rvtEnv) vbRouter() http.Handler {
	r := chi.NewRouter()
	r.Post("/api/v1/activities/value-decisions/bulk", e.h.BulkValueDecisions)
	r.Get("/api/v1/value-jobs/{id}", e.h.GetValueJob)
	return r
}

// vbPost sends a bulk request as userID; a string body is sent verbatim.
func (e *rvtEnv) vbPost(userID string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	var buf bytes.Buffer
	if s, ok := body.(string); ok {
		buf.WriteString(s)
	} else if err := json.NewEncoder(&buf).Encode(body); err != nil {
		e.t.Fatalf("encode body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/value-decisions/bulk", &buf)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rec := httptest.NewRecorder()
	e.vbRouter().ServeHTTP(rec, req)
	return rec
}

// vbStart sends a bulk request that must start a job for want activities;
// it returns the job id.
func (e *rvtEnv) vbStart(body any, want int64) string {
	e.t.Helper()
	rec := e.vbPost(e.userID, body)
	if rec.Code != http.StatusAccepted {
		e.t.Fatalf("bulk %v: %d %s, want 202", body, rec.Code, rec.Body.String())
	}
	var resp valueBulkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.JobID == "" || resp.Activities != want {
		e.t.Fatalf("bulk %v: body %s, want a job for %d activities", body, rec.Body.String(), want)
	}
	return resp.JobID
}

// vbRun claims the user's value_bulk job and runs it.
func (e *rvtEnv) vbRun(ctx context.Context) (*database.LeaseJob, string, error) {
	e.t.Helper()
	worker := "test-worker/" + uuid.NewString()
	job, err := e.h.DB.ClaimUserLeaseJob(e.ctx, worker, e.userID, []string{database.JobTypeValueBulk}, time.Minute)
	if err != nil || job == nil {
		e.t.Fatalf("claim value_bulk job: %+v, %v", job, err)
	}
	return job, worker, e.h.runValueBulkJob(ctx, job, worker, time.Minute)
}

// vbJob returns the job's status and counts through GET /value-jobs/{id}.
func (e *rvtEnv) vbJob(jobID string) (string, database.ValueBulkJobCounts) {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/value-jobs/"+jobID, nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, e.userID))
	rec := httptest.NewRecorder()
	e.vbRouter().ServeHTTP(rec, req)
	var body struct {
		Status    string                       `json:"status"`
		JobType   string                       `json:"job_type"`
		ValueBulk *database.ValueBulkJobCounts `json:"value_bulk"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.JobType != database.JobTypeValueBulk {
		e.t.Fatalf("GET value job: %d %s", rec.Code, rec.Body.String())
	}
	if body.ValueBulk == nil {
		return body.Status, database.ValueBulkJobCounts{}
	}
	return body.Status, *body.ValueBulk
}

// vbFITAscent is rvtFIT with the session ascent and descent replaced.
func vbFITAscent(t *testing.T, sessionDistM float64, ascent uint16) []byte {
	t.Helper()
	fit, err := decoder.New(bytes.NewReader(rvtFIT(t, sessionDistM))).Decode()
	if err != nil {
		t.Fatalf("decode synthetic FIT: %v", err)
	}
	for i := range fit.Messages {
		if fit.Messages[i].Num == mesgnum.Session {
			s := mesgdef.NewSession(&fit.Messages[i])
			s.TotalAscent, s.TotalDescent = ascent, ascent
			fit.Messages[i] = s.ToMesg(nil)
		}
	}
	buf := new(bytes.Buffer)
	if err := encoder.New(buf).Encode(fit); err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}
	return buf.Bytes()
}

// vbMix are the activities of the synthetic mix; each has one item.
type vbMix struct {
	autoOpen     string // distance: automatic decision gps, open
	autoAcked    string // distance: automatic decision gps, acknowledged
	ruleOpen     string // distance: device rule decision gps, open
	notableHint  string // distance: notable hint suggesting gps
	elevHint     string // elevation: impossible hint suggesting recording
	noSuggestion string // distance: hint without a suggestion
	fallback     string // distance: automatic decision on an availability fallback
	userDecided  string // distance: user decision file
	files        map[string]string
}

func (m vbMix) all() []string {
	return []string{m.autoOpen, m.autoAcked, m.ruleOpen, m.notableHint, m.elevHint, m.noSuggestion, m.fallback, m.userDecided}
}

// vbSetup imports the mix and checks every item's starting state.
func vbSetup(t *testing.T, e *rvtEnv) vbMix {
	t.Helper()
	_, total := rvtTrack()
	m := vbMix{files: map[string]string{}}
	add := func(fit []byte) string {
		id, fileID := e.activity(fit)
		m.files[id] = fileID
		return id
	}
	impossible := rvtRound(total * 0.5)
	notable := rvtRound(total * 1.15)

	e.setSwitch(true)
	m.autoOpen = add(rvtFIT(t, impossible))
	m.autoAcked = add(rvtFIT(t, impossible))
	if err := e.h.DB.AcknowledgeActivityValueDecision(e.ctx, m.autoAcked, valuecheck.MetricDistance, nil); err != nil {
		t.Fatalf("acknowledge setup: %v", err)
	}

	e.setSwitch(false)
	m.ruleOpen = add(rvtFIT(t, notable))
	dev := e.dvrDevice(e.userID, "recorder")
	e.exec(`UPDATE activities SET recording_device_id = $1 WHERE id = $2`, dev, m.ruleOpen)
	if _, err := e.h.DB.PutDeviceValueRule(e.ctx, e.userID, dev, valuecheck.MetricDistance, valuecheck.PolicyStrict); err != nil {
		t.Fatalf("put rule: %v", err)
	}
	if _, err := e.h.DB.ApplyActivityTotals(e.ctx, m.ruleOpen, database.TotalsOptions{Bulk: true}); err != nil {
		t.Fatalf("apply rule: %v", err)
	}
	m.notableHint = add(rvtFIT(t, notable))
	m.elevHint = add(vbFITAscent(t, rvtRound(total), 10))
	m.noSuggestion = add(rvtFIT(t, notable))
	e.exec(`UPDATE activity_value_decisions SET reason_code = 'dist_frozen' WHERE activity_id = $1 AND metric = 'distance'`, m.noSuggestion)
	m.fallback = add(rvtFIT(t, notable))
	e.exec(`
		UPDATE activity_value_decisions
		SET source = 'gps', origin = 'auto', reason_code = 'source_unavailable', review_state = 'open', acknowledged_at = NULL
		WHERE activity_id = $1 AND metric = 'distance'`, m.fallback)
	m.userDecided = add(rvtFIT(t, impossible))
	if rec := e.putDecision(m.userDecided, valuecheck.MetricDistance, "", map[string]string{"source": "file"}); rec.Code != http.StatusOK {
		t.Fatalf("user decision setup: %d %s", rec.Code, rec.Body.String())
	}

	want := map[string]struct {
		metric                 valuecheck.Metric
		source, origin, review string
	}{
		m.autoOpen:     {valuecheck.MetricDistance, "gps", "auto", "open"},
		m.autoAcked:    {valuecheck.MetricDistance, "gps", "auto", "acknowledged"},
		m.ruleOpen:     {valuecheck.MetricDistance, "gps", "device_rule", "open"},
		m.notableHint:  {valuecheck.MetricDistance, "<nil>", "<nil>", "open"},
		m.elevHint:     {valuecheck.MetricElevation, "<nil>", "<nil>", "open"},
		m.noSuggestion: {valuecheck.MetricDistance, "<nil>", "<nil>", "open"},
		m.fallback:     {valuecheck.MetricDistance, "gps", "auto", "open"},
		m.userDecided:  {valuecheck.MetricDistance, "file", "user", "acknowledged"},
	}
	for id, w := range want {
		r, ok := e.row(id, w.metric)
		if !ok || rvtStr(r.Source) != w.source || rvtStr(r.Origin) != w.origin || rvtStr(r.Review) != w.review {
			t.Fatalf("setup %s %s: %s/%s/%s, want %s/%s/%s", id, w.metric,
				rvtStr(r.Source), rvtStr(r.Origin), rvtStr(r.Review), w.source, w.origin, w.review)
		}
	}
	// Exactly one item per activity: the other metrics have nothing to
	// review.
	if n := e.vtrCount(`SELECT count(*) FROM activity_value_decisions WHERE user_id = $1 AND review_state IS NOT NULL`, e.userID); n != 8 {
		t.Fatalf("setup: %d rows with a review state, want 8", n)
	}
	sugg := func(id string, metric valuecheck.Metric) *database.ActivityValueSuggestion {
		vc, err := e.h.DB.GetActivityValueCheck(e.ctx, id)
		if err != nil || vc == nil {
			t.Fatalf("value check %s: %v", id, err)
		}
		return vc.Metric(metric).Suggested
	}
	if s := sugg(m.notableHint, valuecheck.MetricDistance); s == nil || s.Source != valuecheck.SourceGPS {
		t.Fatalf("setup: notable hint suggests %+v, want gps", s)
	}
	if r, _ := e.row(m.elevHint, valuecheck.MetricElevation); rvtStr(r.Reason) != string(valuecheck.RuleElevGain) {
		t.Fatalf("setup: elevation reason %s, want %s", rvtStr(r.Reason), valuecheck.RuleElevGain)
	}
	if s := sugg(m.elevHint, valuecheck.MetricElevation); s == nil || s.Source != valuecheck.SourceRecording {
		t.Fatalf("setup: elevation hint suggests %+v, want recording", s)
	}
	if s := sugg(m.noSuggestion, valuecheck.MetricDistance); s != nil {
		t.Fatalf("setup: hint suggests %+v, want none", s)
	}
	return m
}

// vbSnapshot returns the rows of all three metrics of the activities.
func (e *rvtEnv) vbSnapshot(ids []string) map[string]rvtRow {
	out := map[string]rvtRow{}
	for _, id := range ids {
		for _, m := range []valuecheck.Metric{valuecheck.MetricDistance, valuecheck.MetricElevation, valuecheck.MetricMovingTime} {
			if r, ok := e.row(id, m); ok {
				out[id+"/"+string(m)] = r
			}
		}
	}
	return out
}

// vbExpect is the expected row of one changed item.
type vbExpect struct {
	metric                 valuecheck.Metric
	source, origin, review string
}

// vbCheck checks that exactly the expected items changed (with a version
// bump) and every other row is as before.
func (e *rvtEnv) vbCheck(before map[string]rvtRow, ids []string, want map[string]vbExpect) {
	e.t.Helper()
	after := e.vbSnapshot(ids)
	for key, b := range before {
		a := after[key]
		id, metric, _ := strings.Cut(key, "/")
		if w, ok := want[id]; ok && string(w.metric) == metric {
			if rvtStr(a.Source) != w.source || rvtStr(a.Origin) != w.origin || rvtStr(a.Review) != w.review || a.Version <= b.Version {
				e.t.Errorf("%s: %s/%s/%s v%d, want %s/%s/%s after v%d", key,
					rvtStr(a.Source), rvtStr(a.Origin), rvtStr(a.Review), a.Version, w.source, w.origin, w.review, b.Version)
			}
			continue
		}
		if rvtStr(a.Source) != rvtStr(b.Source) || rvtStr(a.Origin) != rvtStr(b.Origin) ||
			rvtStr(a.Review) != rvtStr(b.Review) || a.Version != b.Version {
			e.t.Errorf("%s changed: %s/%s/%s v%d → %s/%s/%s v%d", key,
				rvtStr(b.Source), rvtStr(b.Origin), rvtStr(b.Review), b.Version,
				rvtStr(a.Source), rvtStr(a.Origin), rvtStr(a.Review), a.Version)
		}
	}
}

// Each action changes exactly its items on the mix and counts them; the
// .meta companion is refreshed for the written decisions.
func TestValueBulk_Actions(t *testing.T) {
	type tc struct {
		action           database.ValueBulkAction
		activities       int64
		changed, skipped int64
		want             func(m vbMix) map[string]vbExpect
	}
	for _, c := range []tc{
		{database.ValueBulkAcknowledge, 2, 2, 0, func(m vbMix) map[string]vbExpect {
			return map[string]vbExpect{
				m.autoOpen: {valuecheck.MetricDistance, "gps", "auto", "acknowledged"},
				m.ruleOpen: {valuecheck.MetricDistance, "gps", "device_rule", "acknowledged"},
			}
		}},
		{database.ValueBulkApplySuggested, 3, 2, 1, func(m vbMix) map[string]vbExpect {
			return map[string]vbExpect{
				m.notableHint: {valuecheck.MetricDistance, "gps", "user", "acknowledged"},
				m.elevHint:    {valuecheck.MetricElevation, "recording", "user", "acknowledged"},
			}
		}},
		{database.ValueBulkIgnore, 3, 3, 0, func(m vbMix) map[string]vbExpect {
			return map[string]vbExpect{
				m.notableHint:  {valuecheck.MetricDistance, "file", "user", "acknowledged"},
				m.elevHint:     {valuecheck.MetricElevation, "file", "user", "acknowledged"},
				m.noSuggestion: {valuecheck.MetricDistance, "file", "user", "acknowledged"},
			}
		}},
		// The file value applies again and the finding stays open.
		{database.ValueBulkRevertAuto, 2, 2, 0, func(m vbMix) map[string]vbExpect {
			return map[string]vbExpect{
				m.autoOpen:  {valuecheck.MetricDistance, "<nil>", "<nil>", "open"},
				m.autoAcked: {valuecheck.MetricDistance, "<nil>", "<nil>", "open"},
			}
		}},
	} {
		t.Run(string(c.action), func(t *testing.T) {
			e, fs := newVCEnv(t)
			e.vtrCleanupJobs()
			m := vbSetup(t, e)
			before := e.vbSnapshot(m.all())
			fs.metaMu.Lock()
			clear(fs.metas)
			fs.metaMu.Unlock()

			e.exec(`DELETE FROM activity_derived_recompute_queue WHERE activity_id = ANY($1::uuid[])`, m.all())
			jobID := e.vbStart(map[string]string{"action": string(c.action)}, c.activities)
			job, _, err := e.vbRun(e.ctx)
			if err != nil || job.ID != jobID {
				t.Fatalf("run job %s: %v (ran %s)", jobID, err, job.ID)
			}
			status, counts := e.vbJob(jobID)
			if status != "completed" || counts.Action != c.action || counts.Processed != c.activities ||
				counts.Changed != c.changed || counts.Skipped != c.skipped || counts.Queued != 0 || counts.Errors != 0 {
				t.Fatalf("job %s counts %+v, want processed %d changed %d skipped %d", status, counts, c.activities, c.changed, c.skipped)
			}
			want := c.want(m)
			e.vbCheck(before, m.all(), want)
			if c.action == database.ValueBulkRevertAuto {
				// The changed totals queue their derived recompute as part
				// of a batch.
				var n int
				var allBulk bool
				if err := e.pool.QueryRow(e.ctx, `
					SELECT count(*), COALESCE(bool_and(bulk), false) FROM activity_derived_recompute_queue
					WHERE activity_id = ANY($1::uuid[])`, []string{m.autoOpen, m.autoAcked}).Scan(&n, &allBulk); err != nil || n != 2 || !allBulk {
					t.Fatalf("derived recompute rows %d, all bulk %t, %v; want 2 bulk rows", n, allBulk, err)
				}
			}

			// .meta: refreshed for every decision written or taken back,
			// for nothing else (an acknowledgement writes no decision).
			reverts := c.action == database.ValueBulkRevertAuto
			for _, id := range m.all() {
				fs.metaMu.Lock()
				_, wrote := fs.metas[m.files[id]]
				fs.metaMu.Unlock()
				w, changed := want[id]
				if expect := changed && (w.origin == "user" || reverts); wrote != expect {
					t.Errorf("%s: .meta written %t, want %t", id, wrote, expect)
				}
				switch {
				case !wrote:
				case reverts:
					for _, d := range fs.metaDecisions(t, m.files[id]) {
						if d.Metric == string(w.metric) {
							t.Errorf("%s: .meta lists %+v after the revert, want no %s decision", id, d, w.metric)
						}
					}
				case !hasMetaDecision(fs.metaDecisions(t, m.files[id]), w.metric, valuecheck.Source(w.source)):
					t.Errorf("%s: .meta lists %+v, want %s %s", id, fs.metaDecisions(t, m.files[id]), w.metric, w.source)
				}
			}

			// Nothing left: the same request answers 200 without a job.
			if c.action != database.ValueBulkApplySuggested {
				rec := e.vbPost(e.userID, map[string]string{"action": string(c.action)})
				if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"job_id":"","activities":0}` {
					t.Fatalf("repeat: %d %s, want 200 without a job", rec.Code, rec.Body.String())
				}
			}
		})
	}
}

// revert_auto restores the file value with the finding open, and a later
// re-check under the switch makes no new automatic correction. An automatic
// decision whose imported value is not known (no write path leaves one; the
// row is set up by hand) is skipped and stays as it is: the value it would
// restore is unknown, and the user's file decision would close the finding.
func TestValueBulk_RevertAutoSurvivesRecheck(t *testing.T) {
	e, fs := newVCEnv(t)
	e.vtrCleanupJobs()
	_, total := rvtTrack()
	e.setSwitch(true)
	reverted, _ := e.activity(rvtFIT(t, rvtRound(total*0.5)))
	unknown, unknownFile := e.activity(rvtFIT(t, rvtRound(total*0.5)))
	e.exec(`DELETE FROM activity_value_decisions WHERE activity_id = $1 AND metric = 'distance'`, unknown)
	e.exec(`UPDATE activities SET distance_m = $2, distance_source = 'computed' WHERE id = $1`, unknown, total)
	e.exec(`
		INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin,
			applied_value, algorithm_version, review_state, acknowledged_at)
		VALUES ($1, $2, 'distance', 'gps', 'auto', $3, 1, 'acknowledged', now())`,
		unknown, e.userID, total)
	fs.metaMu.Lock()
	clear(fs.metas)
	fs.metaMu.Unlock()

	jobID := e.vbStart(map[string]any{"action": "revert_auto", "metrics": []string{"distance"}}, 2)
	if _, _, err := e.vbRun(e.ctx); err != nil {
		t.Fatalf("run: %v", err)
	}
	if status, c := e.vbJob(jobID); status != "completed" || c.Processed != 2 || c.Changed != 1 || c.Queued != 0 || c.Skipped != 1 || c.Errors != 0 {
		t.Fatalf("job %s counts %+v, want changed 1 skipped 1", status, c)
	}
	if st, ok := e.vtrState(unknown, valuecheck.MetricDistance); ok {
		t.Fatalf("transition %+v for the decision with an unknown file value, want none", st)
	}
	if n := e.vtrRunningJobs(); n != 0 {
		t.Fatalf("value_transition jobs %d, want none", n)
	}
	fs.metaMu.Lock()
	_, wrote := fs.metas[unknownFile]
	fs.metaMu.Unlock()
	if wrote {
		t.Fatal(".meta refreshed for a skipped item")
	}
	if r, _ := e.row(unknown, valuecheck.MetricDistance); rvtStr(r.Source) != "gps" || rvtStr(r.Origin) != "auto" || rvtStr(r.Review) != "acknowledged" {
		t.Fatalf("skipped item: %s/%s/%s, want the automatic decision unchanged", rvtStr(r.Source), rvtStr(r.Origin), rvtStr(r.Review))
	}

	// The revert survives a re-check with the switch on: no new automatic
	// correction, the finding stays open.
	e.exec(`DELETE FROM activity_value_check_cache WHERE activity_id = $1`, reverted)
	if _, err := e.h.DB.ApplyActivityTotals(e.ctx, reverted, database.TotalsOptions{}); err != nil {
		t.Fatalf("re-check: %v", err)
	}
	if r, _ := e.row(reverted, valuecheck.MetricDistance); r.Source != nil || r.Origin != nil || rvtStr(r.Review) != "open" {
		t.Fatalf("after re-check: %s/%s/%s, want an open hint without a decision", rvtStr(r.Source), rvtStr(r.Origin), rvtStr(r.Review))
	}
}

// Explicit ids and metrics narrow the selection.
func TestValueBulk_IDsAndMetrics(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	m := vbSetup(t, e)
	before := e.vbSnapshot(m.all())

	// The elevation hint only, although three hints are open.
	e.vbStart(map[string]any{"action": "ignore", "metrics": []string{"elevation"}}, 1)
	if _, _, err := e.vbRun(e.ctx); err != nil {
		t.Fatalf("run: %v", err)
	}
	// One of two hints by id (an id without an item counts no activity).
	e.vbStart(map[string]any{"action": "ignore", "activity_ids": []string{m.notableHint, m.autoOpen, m.notableHint}}, 1)
	if _, _, err := e.vbRun(e.ctx); err != nil {
		t.Fatalf("run: %v", err)
	}
	e.vbCheck(before, m.all(), map[string]vbExpect{
		m.elevHint:    {valuecheck.MetricElevation, "file", "user", "acknowledged"},
		m.notableHint: {valuecheck.MetricDistance, "file", "user", "acknowledged"},
	})
	// Ids of the user without items: no job.
	rec := e.vbPost(e.userID, map[string]any{"action": "acknowledge", "activity_ids": []string{m.userDecided}})
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"job_id":"","activities":0}` {
		t.Fatalf("no items: %d %s", rec.Code, rec.Body.String())
	}
}

// A run stopped after a write but before its batch was stored resumes from
// the stored cursor; the end state is exact, the lost write is not counted.
func TestValueBulk_ResumeAfterStop(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	m := vbSetup(t, e)
	before := e.vbSnapshot(m.all())
	prevBatch := valueBulkBatchSize
	valueBulkBatchSize = 1
	t.Cleanup(func() { valueBulkBatchSize = prevBatch; valueBulkAfterActivity = nil })

	jobID := e.vbStart(map[string]string{"action": "ignore"}, 3)
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	var seen []string
	valueBulkAfterActivity = func(id string) {
		seen = append(seen, id)
		if len(seen) == 2 {
			cancel() // the second batch's write is done, its cursor not stored
		}
	}
	job, worker, err := e.vbRun(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("first run: %v, want context.Canceled", err)
	}
	valueBulkAfterActivity = nil
	var cursor string
	var progress int64
	if err := e.pool.QueryRow(e.ctx, `SELECT COALESCE(cursor_activity_id::text, ''), progress_current FROM background_jobs WHERE id = $1`,
		jobID).Scan(&cursor, &progress); err != nil {
		t.Fatal(err)
	}
	if cursor != seen[0] || progress != 1 {
		t.Fatalf("stored cursor %s progress %d, want %s 1", cursor, progress, seen[0])
	}
	if err := e.h.DB.ReleaseLeaseJob(e.ctx, job.ID, worker); err != nil {
		t.Fatal(err)
	}

	if _, _, err := e.vbRun(e.ctx); err != nil {
		t.Fatalf("resumed run: %v", err)
	}
	e.vbCheck(before, m.all(), map[string]vbExpect{
		m.notableHint:  {valuecheck.MetricDistance, "file", "user", "acknowledged"},
		m.elevHint:     {valuecheck.MetricElevation, "file", "user", "acknowledged"},
		m.noSuggestion: {valuecheck.MetricDistance, "file", "user", "acknowledged"},
	})
	if status, c := e.vbJob(jobID); status != "completed" || c.Processed != 2 || c.Changed != 2 || c.Errors != 0 {
		t.Fatalf("job %s counts %+v, want processed 2 changed 2 (the write before the stop is not counted)", status, c)
	}
}

// Validation, ownership and the running job.
func TestValueBulk_RequestErrorsAndConflict(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	a, _ := e.activity(rvtFIT(t, rvtRound(total*1.15)))
	b, _ := e.activity(rvtFIT(t, rvtRound(total*1.15)))
	other := insertTestUser(t, e.pool)
	foreign := uuid.NewString()
	e.exec(`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'hiking', $3)`, foreign, other, rvtStart)

	tooMany := make([]string, database.MaxValueBulkActivityIDs+1)
	for i := range tooMany {
		tooMany[i] = uuid.NewString()
	}
	for _, c := range []struct {
		name string
		body any
		code string
	}{
		{"unknown action", map[string]string{"action": "delete"}, valueCodeInvalidBulkAction},
		{"no action", map[string]any{}, valueCodeInvalidBulkAction},
		{"unknown metric", map[string]any{"action": "ignore", "metrics": []string{"speed"}}, valueCodeInvalidMetric},
		{"empty metrics", map[string]any{"action": "ignore", "metrics": []string{}}, valueCodeInvalidMetric},
		{"empty ids", map[string]any{"action": "ignore", "activity_ids": []string{}}, valueCodeInvalidBulkIDs},
		{"malformed id", map[string]any{"action": "ignore", "activity_ids": []string{"x"}}, valueCodeInvalidBulkIDs},
		{"other user's id", map[string]any{"action": "ignore", "activity_ids": []string{a, foreign}}, valueCodeInvalidBulkIDs},
		{"unknown id", map[string]any{"action": "ignore", "activity_ids": []string{uuid.NewString()}}, valueCodeInvalidBulkIDs},
		{"too many ids", map[string]any{"action": "ignore", "activity_ids": tooMany}, valueCodeInvalidBulkIDs},
	} {
		rec := e.vbPost(e.userID, c.body)
		if rec.Code != http.StatusBadRequest || problemCode(t, rec) != c.code {
			t.Errorf("%s: %d %s, want 400 %s", c.name, rec.Code, rec.Body.String(), c.code)
		}
	}
	if rec := e.vbPost(e.userID, "not json"); rec.Code != http.StatusBadRequest {
		t.Errorf("malformed body: %d", rec.Code)
	}
	if n := e.vtrCount(`SELECT count(*) FROM background_jobs WHERE user_id = $1 AND job_type = $2`, e.userID, database.JobTypeValueBulk); n != 0 {
		t.Fatalf("%d value_bulk jobs after refused requests", n)
	}
	// Another user's request does not see this user's items.
	if rec := e.vbPost(other, map[string]string{"action": "ignore"}); rec.Code != http.StatusOK {
		t.Fatalf("other user: %d %s, want 200 without a job", rec.Code, rec.Body.String())
	}

	jobID := e.vbStart(map[string]any{"action": "ignore", "activity_ids": []string{a}}, 1)
	var params database.ValueBulkJobParams
	var raw []byte
	if err := e.pool.QueryRow(e.ctx, `SELECT run_params FROM background_jobs WHERE id = $1`, jobID).Scan(&raw); err != nil ||
		json.Unmarshal(raw, &params) != nil {
		t.Fatalf("load params: %v", err)
	}
	if params.UserID != e.userID || params.Action != database.ValueBulkIgnore || len(params.ActivityIDs) != 1 || len(params.Metrics) != 3 {
		t.Fatalf("run_params %s", raw)
	}
	rec := e.vbPost(e.userID, map[string]string{"action": "apply_suggested"})
	var conflict struct {
		Code  string `json:"code"`
		JobID string `json:"job_id"`
	}
	if rec.Code != http.StatusConflict || json.Unmarshal(rec.Body.Bytes(), &conflict) != nil ||
		conflict.Code != valueCodeBulkRunning || conflict.JobID != jobID {
		t.Fatalf("second request: %d %s, want 409 already_running with %s", rec.Code, rec.Body.String(), jobID)
	}

	// The running job completes between the refused insert and the lookup:
	// the insert is tried again.
	valueBulkBeforeRunningLookup = func() {
		e.exec(`UPDATE background_jobs SET status = 'completed', finished_at = now() WHERE id = $1`, jobID)
	}
	t.Cleanup(func() { valueBulkBeforeRunningLookup = nil })
	next := e.vbStart(map[string]any{"action": "ignore", "activity_ids": []string{b}}, 1)
	if next == jobID {
		t.Fatal("no new job after the running one completed")
	}
}
