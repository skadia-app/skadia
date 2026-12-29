package handler

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/event"
)

// dedupSteps are the statements whose order matters in a run.
var dedupSteps = []struct{ name, sql string }{
	{"lock", "pg_try_advisory_lock"},
	{"unlock", "pg_advisory_unlock"},
	{"by id", "WHERE a.id = ANY($1::uuid[])\n\t\t  AND u.deleted_at IS NULL"},
	{"batch", "ORDER BY a.id ASC LIMIT"},
	{"count", "count(*) - count(DISTINCT time)"},
	{"progress", "SET progress_current"},
	{"report", "SET metadata = $1"},
	{"end", "finished_at = NOW(), error = NULLIF"},
}

type dedupJobEnv struct {
	t      *testing.T
	pool   *pgxpool.Pool
	log    *statementLog
	h      *Handler
	userID string
	jobID  string
}

// newDedupJobEnv prepares a user and a running job for a direct run.
func newDedupJobEnv(t *testing.T) *dedupJobEnv {
	t.Helper()
	ctx := context.Background()
	pool := testdb.Open(t)
	cleanupSystemDedupJobs(t, pool)
	_, _ = pool.Exec(ctx, `DELETE FROM background_jobs WHERE user_id = $1 AND job_type = $2`,
		adminStreamDedupSystemUser, adminStreamDedupJobType)
	jobID, created, err := (&database.DB{Pool: pool}).InsertBackgroundJobGuarded(ctx, adminStreamDedupSystemUser, adminStreamDedupJobType, nil, nil, 10)
	if err != nil || !created {
		t.Fatalf("insert job: %v, %v", created, err)
	}

	log := &statementLog{}
	return &dedupJobEnv{t: t, pool: pool, log: log, h: &Handler{DB: &database.DB{Pool: tracedTestPool(t, log)}}, userID: insertDedupTestUser(t, ctx, pool), jobID: jobID}
}

// activities adds recordings with one row, or with the same row twice, and
// returns their ids in the order of a scan.
func (e *dedupJobEnv) activities(n int, duplicate bool) []string {
	e.t.Helper()
	ctx := context.Background()
	start := time.Date(2026, 4, 12, 8, 0, 0, 0, time.UTC)
	hr := int16(140)
	ids := make([]string, n)
	for i := range ids {
		ids[i] = insertDedupTestActivity(e.t, ctx, e.pool, e.userID, start, 1000, 5, 140)
		insertRawStreamRow(e.t, ctx, e.pool, ids[i], start, nil, nil, &hr, nil)
		if duplicate {
			insertRawStreamRow(e.t, ctx, e.pool, ids[i], start, nil, nil, &hr, nil)
		}
	}
	slices.Sort(ids)
	return ids
}

func (e *dedupJobEnv) params(change func(*parsedStreamDedupParams)) parsedStreamDedupParams {
	p := parsedStreamDedupParams{UserID: &e.userID, ConflictMode: "skip", Policy: activityutil.ConflictSkip, Limit: 100, MaxScanned: 1000, DryRun: true}
	if change != nil {
		change(&p)
	}
	return p
}

func (e *dedupJobEnv) report() StreamDedupReport {
	e.t.Helper()
	job, err := (&database.DB{Pool: e.pool}).GetBackgroundJobByType(context.Background(), adminStreamDedupSystemUser, adminStreamDedupJobType, e.jobID)
	if err != nil || job == nil {
		e.t.Fatalf("load job: %v, %v", job, err)
	}
	return streamDedupReportFromJob(job)
}

// steps returns the steps of the run in their order.
func (e *dedupJobEnv) steps() []string {
	var steps []string
	for _, statement := range e.log.statements() {
		for _, step := range dedupSteps {
			// The recompute of an activity takes locks of its own.
			if strings.Contains(step.sql, "advisory") && !slices.Contains(statement.args, any(database.LockAdminStreamDedup)) {
				continue
			}
			if strings.Contains(statement.sql, step.sql) {
				steps = append(steps, step.name)
			}
		}
	}
	return steps
}

// assertSteps compares the steps without the progress reports, which depend on
// the time a run takes.
func (e *dedupJobEnv) assertSteps(want ...string) {
	e.t.Helper()
	var got []string
	steps := e.steps()
	for i := 0; i < len(steps); i++ {
		if steps[i] == "progress" {
			i++ // the report that follows
			continue
		}
		got = append(got, steps[i])
	}
	if !slices.Equal(got, want) {
		e.t.Errorf("steps = %v\nwant    %v", got, want)
	}
}

// assertFailed compares the error of the job and those of the report.
func (e *dedupJobEnv) assertFailed(rep StreamDedupReport, errText string, errs ...string) {
	e.t.Helper()
	jobError := ""
	if rep.Error != nil {
		jobError = plainDedupError(*rep.Error)
	}
	if rep.Status != "failed" || jobError != errText {
		e.t.Errorf("status = %q, error = %q, want failed with %q", rep.Status, jobError, errText)
	}
	e.assertErrors(rep, errs...)
}

func (e *dedupJobEnv) assertErrors(rep StreamDedupReport, want ...string) {
	e.t.Helper()
	got := make([]string, 0, len(rep.Errors))
	for _, s := range rep.Errors {
		got = append(got, plainDedupError(s))
	}
	if !slices.Equal(got, want) {
		e.t.Errorf("errors = %q, want %q", got, want)
	}
}

// plainDedupError drops the words the driver puts in front of a cancelled context.
func plainDedupError(s string) string {
	return strings.ReplaceAll(s, "timeout: context already done: ", "")
}

func TestStreamDedupJob_RequestedActivities(t *testing.T) {
	e := newDedupJobEnv(t)
	e.h.DB.Pool, e.h.DB.Accounts = strict.Open(t, e.log)
	clean, double := e.activities(1, false)[0], e.activities(1, true)[0]
	foreign, missing := *e, uuid.NewString()
	foreign.userID = insertDedupTestUser(t, context.Background(), e.pool)
	other := foreign.activities(1, true)[0]

	e.h.runAdminStreamDedupJob(context.Background(), e.jobID, e.params(func(p *parsedStreamDedupParams) {
		p.ActivityIDs = []string{missing, double, other, clean}
		p.Limit, p.MaxScanned = 4, 4
	}))

	rep := e.report()
	if rep.Status != "completed" || rep.Error != nil || !rep.Exhausted || len(rep.Errors) != 0 {
		t.Errorf("report = %+v, want a completed scan of everything", rep)
	}
	if rep.ScannedActivities != 2 || rep.AffectedActivities != 1 || rep.TotalExtraRowsFound != 1 || rep.CleanedActivities != 0 {
		t.Errorf("counts = %+v, want two scanned and one affected", rep)
	}
	// Recordings of another user are not found, in the order of the request.
	if want := []string{missing, other}; !slices.Equal(rep.NotFoundActivityIDs, want) {
		t.Errorf("not found = %v, want %v", rep.NotFoundActivityIDs, want)
	}
	if want := max(clean, double); rep.NextAfterActivityID != want {
		t.Errorf("next after = %s, want %s", rep.NextAfterActivityID, want)
	}
	e.assertSteps("lock", "by id", "count", "count", "unlock", "report", "end")
}

func TestStreamDedupJob_StopsAtLimits(t *testing.T) {
	for name, tc := range map[string]struct {
		limit, maxScanned int
		duplicate         bool
		scanned           int
	}{
		"scanned clean":    {limit: 100, maxScanned: 2, scanned: 2},
		"scanned affected": {limit: 100, maxScanned: 2, duplicate: true, scanned: 2},
		"affected":         {limit: 1, maxScanned: 100, duplicate: true, scanned: 1},
		"last recording":   {limit: 100, maxScanned: 3, scanned: 3},
	} {
		t.Run(name, func(t *testing.T) {
			e := newDedupJobEnv(t)
			ids := e.activities(3, tc.duplicate)
			e.h.runAdminStreamDedupJob(context.Background(), e.jobID, e.params(func(p *parsedStreamDedupParams) {
				p.Limit, p.MaxScanned = tc.limit, tc.maxScanned
			}))
			rep := e.report()
			if rep.Status != "completed" || rep.Exhausted || rep.ScannedActivities != tc.scanned || rep.NextAfterActivityID != ids[tc.scanned-1] {
				t.Errorf("report = %+v, want %d scanned and more to come", rep, tc.scanned)
			}
		})
	}
}

func TestStreamDedupJob_CountErrors(t *testing.T) {
	run := func(t *testing.T, activities, maxScanned int) (StreamDedupReport, []string, *dedupJobEnv) {
		e := newDedupJobEnv(t)
		ids := e.activities(activities, true)
		e.h.DB = &database.DB{Pool: hookedTestPool(t, queryHook{text: "count(DISTINCT time)", fail: func(string) bool { return true }})}
		e.h.runAdminStreamDedupJob(context.Background(), e.jobID, e.params(func(p *parsedStreamDedupParams) { p.MaxScanned = maxScanned }))
		return e.report(), ids, e
	}
	countError := func(id string) string {
		return "activity " + id + ": count stream duplicates for activity " + id + ": context canceled"
	}
	t.Run("all failed", func(t *testing.T) {
		rep, ids, e := run(t, 3, 100)
		e.assertFailed(rep, "all 3 attempted activities failed", countError(ids[0]), countError(ids[1]), countError(ids[2]))
		if !rep.Exhausted || rep.FailedActivities != 3 || !slices.Equal(rep.FailedActivityIDs, ids) || rep.NextAfterActivityID != "" {
			t.Errorf("report = %+v, want three failed", rep)
		}
	})
	t.Run("limit", func(t *testing.T) {
		rep, _, _ := run(t, 3, 2)
		if rep.Exhausted || rep.ScannedActivities != 2 || rep.FailedActivities != 2 {
			t.Errorf("report = %+v, want two failed and more to come", rep)
		}
	})
	t.Run("too many in a row", func(t *testing.T) {
		rep, ids, e := run(t, maxStreamDedupConsecutiveDBError+2, 100)
		last := ids[maxStreamDedupConsecutiveDBError-1]
		var errs []string
		for _, id := range ids[:maxStreamDedupConsecutiveDBError] {
			errs = append(errs, countError(id))
		}
		text := "aborted after 10 consecutive database errors (last: count stream duplicates for activity " + last + ": context canceled)"
		e.assertFailed(rep, text, append(errs, text)...)
		if rep.Exhausted || rep.ScannedActivities != maxStreamDedupConsecutiveDBError {
			t.Errorf("report = %+v, want a stop after ten", rep)
		}
	})
}

func TestStreamDedupJob_ListErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		sql, text string
		ids       []string
	}{
		"batch":  {sql: "ORDER BY a.id ASC LIMIT", text: "list stream dedup candidates batch: context canceled"},
		"by ids": {sql: "a.id = ANY($1::uuid[])", text: "get stream dedup candidates by ids: context canceled", ids: []string{uuid.NewString()}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newDedupJobEnv(t)
			e.h.DB = &database.DB{Pool: hookedTestPool(t, queryHook{text: tc.sql, fail: func(string) bool { return true }})}
			e.h.runAdminStreamDedupJob(context.Background(), e.jobID, e.params(func(p *parsedStreamDedupParams) { p.ActivityIDs = tc.ids }))
			rep := e.report()
			e.assertFailed(rep, tc.text, tc.text)
			if rep.Exhausted || rep.NotFoundActivityIDs != nil {
				t.Errorf("report = %+v, want nothing about the recordings", rep)
			}
		})
	}
}

// A run reads the recordings in batches and scans every one once.
func TestStreamDedupJob_SeveralBatches(t *testing.T) {
	e := newDedupJobEnv(t)
	ids := e.activities(streamDedupKeysetBatchSize+3, false)
	e.h.runAdminStreamDedupJob(context.Background(), e.jobID, e.params(nil))
	rep := e.report()
	if rep.Status != "completed" || !rep.Exhausted || rep.ScannedActivities != len(ids) || rep.NextAfterActivityID != ids[len(ids)-1] {
		t.Errorf("report = %+v, want all %d scanned up to %s", rep, len(ids), ids[len(ids)-1])
	}
	counted := make([]string, 0, len(ids))
	for _, statement := range e.log.containing("count(DISTINCT time)") {
		counted = append(counted, statement.args[0].(string))
	}
	if !slices.Equal(counted, ids) {
		t.Errorf("%d recordings counted, want each of the %d once and in order", len(counted), len(ids))
	}
}

// A recording that cannot be cleaned is reported as failed, and the next run
// begins before it.
func TestStreamDedupJob_CleaningFails(t *testing.T) {
	for name, tc := range map[string]struct {
		dryRun  bool
		cleaned int
	}{
		"dry run": {dryRun: true},
		"apply":   {cleaned: 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := newDedupJobEnv(t)
			ids := e.activities(2, true)
			counted := 0
			e.h.DB = &database.DB{Pool: hookedTestPool(t, queryHook{fail: func(sql string) bool {
				if strings.Contains(sql, "count(DISTINCT time)") {
					counted++
				}
				return counted == 2 && strings.Contains(sql, "FROM activity_streams") && !strings.Contains(sql, "count(DISTINCT time)")
			}})}
			e.h.runAdminStreamDedupJob(context.Background(), e.jobID, e.params(func(p *parsedStreamDedupParams) { p.DryRun = tc.dryRun }))
			rep := e.report()
			e.assertErrors(rep, "activity "+ids[1]+": load streams: get stream points: context canceled")
			if rep.Status != "completed" || rep.ScannedActivities != 2 || rep.AffectedActivities != 1 || rep.CleanedActivities != tc.cleaned {
				t.Errorf("report = %+v, want one of two affected and %d cleaned", rep, tc.cleaned)
			}
			if rep.FailedActivities != 1 || !slices.Equal(rep.FailedActivityIDs, ids[1:]) || rep.NextAfterActivityID != ids[0] {
				t.Errorf("report = %+v, want the second recording failed and the next run after the first", rep)
			}
		})
	}
}

// Only errors in a row end a run early.
func TestStreamDedupJob_ErrorsWithSuccessBetween(t *testing.T) {
	e := newDedupJobEnv(t)
	ids := e.activities(maxStreamDedupConsecutiveDBError+1, true)
	counted := 0
	e.h.DB = &database.DB{Pool: hookedTestPool(t, queryHook{text: "count(DISTINCT time)", fail: func(string) bool {
		counted++
		return counted != 5
	}})}
	e.h.runAdminStreamDedupJob(context.Background(), e.jobID, e.params(nil))
	rep := e.report()
	if rep.Status != "completed" || !rep.Exhausted || rep.ScannedActivities != len(ids) || rep.FailedActivities != len(ids)-1 || rep.NextAfterActivityID != ids[4] {
		t.Errorf("report = %+v, want all but the fifth of %d failed", rep, len(ids))
	}
}

// Rows far outside a recording count only if it is named in the request.
func TestStreamDedupJob_RowsOutsideRecording(t *testing.T) {
	for name, named := range map[string]bool{"scan": false, "by ids": true} {
		t.Run(name, func(t *testing.T) {
			e := newDedupJobEnv(t)
			ids := e.activities(1, false)
			hr := int16(140)
			for range 2 {
				insertRawStreamRow(t, context.Background(), e.pool, ids[0], time.Date(2026, 4, 12, 14, 0, 0, 0, time.UTC), nil, nil, &hr, nil)
			}
			want := 0
			e.h.runAdminStreamDedupJob(context.Background(), e.jobID, e.params(func(p *parsedStreamDedupParams) {
				if named {
					p.ActivityIDs, want = ids, 1
				}
			}))
			if rep := e.report(); rep.Status != "completed" || rep.ScannedActivities != 1 || rep.AffectedActivities != want {
				t.Errorf("report = %+v, want %d affected", rep, want)
			}
		})
	}
}

// A run that cleans a recording refreshes the results of the segments whose
// efforts changed with it.
func TestStreamDedupJob_RefreshesSegments(t *testing.T) {
	e := newDedupJobEnv(t)
	lifts := newImportedLiftEnvIn(t, e.pool)
	ctx := context.Background()
	for _, sql := range []string{
		`UPDATE activities SET visibility = 'public', has_gps = true WHERE id = $1`,
		`INSERT INTO activity_streams SELECT * FROM activity_streams WHERE activity_id = $1 ORDER BY time LIMIT 1`,
	} {
		if _, err := e.pool.Exec(ctx, sql, lifts.activityID); err != nil {
			t.Fatal(err)
		}
	}
	if err := lifts.h.DB.RefreshSegmentResults(ctx, lifts.imported); err != nil {
		t.Fatal(err)
	}
	efforts := func() (n int) {
		t.Helper()
		if err := e.pool.QueryRow(ctx, `SELECT effort_count FROM segments WHERE id = $1`, lifts.imported).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := efforts(); n != 1 {
		t.Fatalf("%d efforts before the run, want 1", n)
	}
	e.h.runAdminStreamDedupJob(ctx, e.jobID, e.params(func(p *parsedStreamDedupParams) {
		p.UserID, p.ActivityIDs, p.DryRun = nil, []string{lifts.activityID}, false
	}))
	if rep := e.report(); rep.CleanedActivities != 1 || rep.RecomputeFailedActivities != 0 {
		t.Fatalf("report = %+v, want one cleaned", rep)
	}
	if n := efforts(); n != 0 {
		t.Errorf("%d efforts after the run, want none: the recording holds no lift", n)
	}
}

// A cancelled run keeps what it has done and says where it stopped.
func TestStreamDedupJob_Cancelled(t *testing.T) {
	for name, byID := range map[string]bool{"batch": false, "by ids": true} {
		t.Run(name, func(t *testing.T) {
			e := newDedupJobEnv(t)
			ids := e.activities(3, false)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			counted := 0
			e.h.DB = &database.DB{Pool: hookedTestPool(t, queryHook{text: "count(DISTINCT time)", onStart: func() {
				if counted++; counted == 2 {
					cancel()
				}
			}})}
			e.h.runAdminStreamDedupJob(ctx, e.jobID, e.params(func(p *parsedStreamDedupParams) {
				if byID {
					p.ActivityIDs = ids
				}
			}))
			rep := e.report()
			e.assertFailed(rep, "context canceled", "activity "+ids[1]+": count stream duplicates for activity "+ids[1]+": context canceled", "context canceled")
			if counted != 2 || rep.ScannedActivities != 2 || rep.NextAfterActivityID != ids[0] || rep.Exhausted {
				t.Errorf("counted %d times, report = %+v, want a stop at the second recording", counted, rep)
			}
		})
	}
}

// A run cancelled during its last recording fails as well and does not count
// that recording as done.
func TestStreamDedupJob_CancelledAtTheEnd(t *testing.T) {
	e := newDedupJobEnv(t)
	e.activities(1, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.h.DB = &database.DB{Pool: hookedTestPool(t, queryHook{text: "count(DISTINCT time)", onEnd: cancel})}
	e.h.runAdminStreamDedupJob(ctx, e.jobID, e.params(nil))
	rep := e.report()
	e.assertFailed(rep, "context canceled", "context canceled")
	if rep.ScannedActivities != 1 || rep.FailedActivities != 0 || rep.NextAfterActivityID != "" {
		t.Errorf("report = %+v, want one scanned and none done", rep)
	}
}

func TestStreamDedupJob_LockHeldElsewhere(t *testing.T) {
	e := newDedupJobEnv(t)
	e.activities(1, true)
	unlock, acquired, err := (&database.DB{Pool: e.pool}).TryAcquireAdminStreamDedupLock(context.Background())
	if err != nil || !acquired {
		t.Fatalf("lock: %v, %v", acquired, err)
	}
	defer unlock()
	e.h.runAdminStreamDedupJob(context.Background(), e.jobID, e.params(nil))
	text := "another stream deduplication job is already running on a cluster replica"
	e.assertFailed(e.report(), text, text)
	e.assertSteps("lock", "report", "end")
}

// Another process can end the job. The run then stops at its next progress
// report and leaves the row alone.
func TestStreamDedupJob_EndedElsewhere(t *testing.T) {
	e := newDedupJobEnv(t)
	e.activities(streamDedupProgressSaveStride+1, false)
	if _, err := e.pool.Exec(context.Background(),
		`UPDATE background_jobs SET status = 'failed', error = 'ended elsewhere', metadata = '{"scanned_activities": 7}' WHERE id = $1`, e.jobID); err != nil {
		t.Fatal(err)
	}
	e.h.runAdminStreamDedupJob(context.Background(), e.jobID, e.params(nil))
	if rep := e.report(); rep.Error == nil || *rep.Error != "ended elsewhere" || rep.ScannedActivities != 7 {
		t.Errorf("report = %+v, want the one of the other process", rep)
	}
	// The first progress report comes after some seconds or a fixed number of
	// recordings, whichever is earlier.
	steps := e.steps()
	counted := len(slices.DeleteFunc(slices.Clone(steps), func(s string) bool { return s != "count" }))
	if counted > streamDedupProgressSaveStride {
		t.Errorf("%d recordings counted, want at most %d", counted, streamDedupProgressSaveStride)
	}
	want := slices.Concat([]string{"lock", "batch"}, slices.Repeat([]string{"count"}, counted), []string{"progress", "report", "unlock"})
	if !slices.Equal(steps, want) {
		t.Errorf("steps = %v\nwant    %v", steps, want)
	}
}

type panickingInvalidator struct{ event.AnalyticsInvalidator }

func (panickingInvalidator) PublishAnalyticsInvalidate(string) error { panic("no connection") }

// A panic ends the job, after the lock is free.
func TestStreamDedupJob_Panic(t *testing.T) {
	e := newDedupJobEnv(t)
	ids := e.activities(1, true)
	e.h.AnalyticsInvalidator = panickingInvalidator{}
	e.h.runAdminStreamDedupJob(context.Background(), e.jobID, e.params(func(p *parsedStreamDedupParams) { p.DryRun = false }))
	rep := e.report()
	e.assertFailed(rep, "internal panic: no connection", "internal panic: no connection")
	if rep.CleanedActivities != 1 || rep.NextAfterActivityID != ids[0] {
		t.Errorf("report = %+v, want the cleaned recording", rep)
	}
	e.assertSteps("lock", "batch", "count", "unlock", "report", "end")
}

// A run tells every user once, in a fixed order, and notes the open chunks.
func TestStreamDedupJob_TellsAffectedUsersOnce(t *testing.T) {
	e := newDedupJobEnv(t)
	e.h.DB.Pool, e.h.DB.Accounts = strict.Open(t, e.log)
	ids := e.activities(2, true)
	untouched := *e
	untouched.userID = insertDedupTestUser(t, context.Background(), e.pool)
	second := *e
	second.userID = insertDedupTestUser(t, context.Background(), e.pool)
	ids = slices.Concat(ids, second.activities(2, true), untouched.activities(1, false))
	inv := &event.FakeInvalidator{}
	e.h.AnalyticsInvalidator = inv
	e.h.runAdminStreamDedupJob(context.Background(), e.jobID, e.params(func(p *parsedStreamDedupParams) {
		p.UserID, p.ActivityIDs, p.DryRun, p.Limit, p.MaxScanned = nil, ids, false, len(ids), len(ids)
	}))
	want := []string{e.userID, second.userID}
	slices.Sort(want)
	if got := inv.CallsCopy(); !slices.Equal(got, want) {
		t.Errorf("told %v, want %v", got, want)
	}
	rep := e.report()
	if rep.Status != "completed" || rep.CleanedActivities != 4 || rep.TotalRowsRemoved != 4 || rep.Note != streamDedupRecompressNote {
		b, _ := json.Marshal(rep)
		t.Errorf("report = %s, want four cleaned", b)
	}
}
