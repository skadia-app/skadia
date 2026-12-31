package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// --- lease job fixtures ------------------------------------------------------

func (e *vtEnv) valueCheckJob(p ValueCheckJobParams) string {
	e.t.Helper()
	if p.UserID == "" {
		p.UserID = e.user
	}
	b, err := json.Marshal(p)
	if err != nil {
		e.t.Fatalf("marshal params: %v", err)
	}
	id, ok, err := e.db.InsertLeaseJob(e.ctx, e.user, JobTypeValueCheck, b)
	if err != nil || !ok {
		e.t.Fatalf("InsertLeaseJob: %q %v %v", id, ok, err)
	}
	e.t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, id)
	})
	return id
}

func (e *vtEnv) claim(worker string, ttl time.Duration) *LeaseJob {
	e.t.Helper()
	j, err := e.db.claimLeaseJob(e.ctx, worker, []string{JobTypeValueCheck}, ttl, []string{e.user})
	if err != nil {
		e.t.Fatalf("ClaimLeaseJob(%s): %v", worker, err)
	}
	return j
}

func (e *vtEnv) expireLease(jobID string) {
	e.t.Helper()
	e.exec(`UPDATE background_jobs SET lease_until = NOW() - INTERVAL '1 second' WHERE id = $1`, jobID)
}

type vtJobRow struct {
	Status, LockedBy, Cursor string
	Progress, Total          int64
	Metadata                 []byte
}

func (e *vtEnv) jobRow(id string) vtJobRow {
	e.t.Helper()
	var r vtJobRow
	var locked, cursor *string
	if err := e.pool.QueryRow(e.ctx, `
		SELECT status, locked_by, cursor_activity_id::text, progress_current, progress_total, COALESCE(metadata, '{}'::jsonb)
		FROM background_jobs WHERE id = $1`, id).Scan(&r.Status, &locked, &cursor, &r.Progress, &r.Total, &r.Metadata); err != nil {
		e.t.Fatalf("load job: %v", err)
	}
	r.LockedBy, r.Cursor = strOrEmpty(locked), strOrEmpty(cursor)
	return r
}

func (e *vtEnv) jobCounts(id string) ValueCheckJobCounts {
	e.t.Helper()
	c, ok, err := ValueCheckCountsFromMetadata(e.jobRow(id).Metadata)
	if err != nil || !ok {
		e.t.Fatalf("job counts: %v %v", ok, err)
	}
	return c
}

// bareActivities inserts n activities without a stream (fast to check)
// and returns their ids in id order.
func (e *vtEnv) bareActivities(n int) []string {
	e.t.Helper()
	for range n {
		e.activity(vtAct{noStream: true})
	}
	var ids []string
	rows, err := e.pool.Query(e.ctx, `SELECT id::text FROM activities WHERE user_id = $1 ORDER BY id`, e.user)
	if err != nil {
		e.t.Fatalf("list activities: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			e.t.Fatalf("scan: %v", err)
		}
		ids = append(ids, id)
	}
	return ids
}

// checkedActivities returns the user's activities that have a cache entry
// (a non-dry check ran for them).
func (e *vtEnv) checkedActivities() map[string]bool {
	e.t.Helper()
	out := map[string]bool{}
	rows, err := e.pool.Query(e.ctx, `SELECT activity_id::text FROM activity_value_check_cache WHERE user_id = $1`, e.user)
	if err != nil {
		e.t.Fatalf("list cache: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			e.t.Fatalf("scan: %v", err)
		}
		out[id] = true
	}
	return out
}

// --- lease primitives ---------------------------------------------------------

func TestLeaseJob_ClaimAdvanceComplete(t *testing.T) {
	e := newVTEnv(t)
	id := e.valueCheckJob(ValueCheckJobParams{})

	// One running job per user and type.
	if _, ok, err := e.db.InsertLeaseJob(e.ctx, e.user, JobTypeValueCheck, nil); err != nil || ok {
		t.Fatalf("second insert: ok=%v err=%v", ok, err)
	}
	if j, err := e.db.claimLeaseJob(e.ctx, "w-a", []string{"other_type"}, time.Minute, []string{e.user}); err != nil || j != nil {
		t.Fatalf("claim other type: %v %v", j, err)
	}
	a := e.claim("w-a", time.Minute)
	if a == nil || a.ID != id || a.UserID != e.user || a.Cursor != "" || a.LockedBy != "w-a" {
		t.Fatalf("claim a: %+v", a)
	}
	// A live lease is never claimed again.
	if b := e.claim("w-b", time.Minute); b != nil {
		t.Fatalf("live lease claimed by b: %+v", b)
	}

	cursor := "00000000-0000-0000-0000-000000000001"
	if err := e.db.AdvanceLeaseJob(e.ctx, id, "w-a", cursor, 7, time.Minute); err != nil {
		t.Fatalf("advance a: %v", err)
	}
	if r := e.jobRow(id); r.Cursor != cursor || r.Progress != 7 || r.LockedBy != "w-a" {
		t.Fatalf("after advance: %+v", r)
	}

	// The lease expires; b takes over with the stored cursor, a has lost it.
	e.expireLease(id)
	b := e.claim("w-b", time.Minute)
	if b == nil || b.Cursor != cursor || b.ProgressCurrent != 7 {
		t.Fatalf("takeover: %+v", b)
	}
	if err := e.db.AdvanceLeaseJob(e.ctx, id, "w-a", cursor, 8, time.Minute); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("advance by a after takeover: %v", err)
	}
	if err := e.db.CompleteLeaseJob(e.ctx, id, "w-a", LeaseJobCompletion{}); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("complete by a after takeover: %v", err)
	}

	// Release hands the job over at once.
	if err := e.db.ReleaseLeaseJob(e.ctx, id, "w-b"); err != nil {
		t.Fatalf("release: %v", err)
	}
	c := e.claim("w-c", time.Minute)
	if c == nil || c.ID != id {
		t.Fatalf("claim after release: %+v", c)
	}
	if err := e.db.CompleteLeaseJob(e.ctx, id, "w-c", LeaseJobCompletion{Metadata: []byte(`{"x":1}`)}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if r := e.jobRow(id); r.Status != "completed" || string(r.Metadata) != `{"x": 1}` {
		t.Fatalf("after complete: %+v %s", r, r.Metadata)
	}
	if j := e.claim("w-d", time.Minute); j != nil {
		t.Fatalf("completed job claimed: %+v", j)
	}
	// The user can start the next run.
	if _, ok, err := e.db.InsertLeaseJob(e.ctx, e.user, JobTypeValueCheck, nil); err != nil || !ok {
		t.Fatalf("insert after completion: ok=%v err=%v", ok, err)
	}
	e.exec(`DELETE FROM background_jobs WHERE user_id = $1`, e.user)
}

// A finished job keeps no count of the attempts it was put off for.
func TestLeaseJob_CompletionDropsTheRetryCount(t *testing.T) {
	e := newVTEnv(t)
	id := e.valueCheckJob(ValueCheckJobParams{})
	e.claim("w-a", time.Minute)
	if err := e.db.RetryLeaseJobLater(e.ctx, id, "w-a", 2, 0); err != nil {
		t.Fatalf("retry later: %v", err)
	}
	e.expireLease(id)
	if b := e.claim("w-b", time.Minute); b == nil || LeaseJobRetries(b.Metadata) != 2 {
		t.Fatalf("claim after the retry: %+v", b)
	}
	if err := e.db.CompleteLeaseJob(e.ctx, id, "w-b", LeaseJobCompletion{}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if r := e.jobRow(id); r.Status != "completed" || strings.Contains(string(r.Metadata), leaseRetriesKey) {
		t.Fatalf("after complete: %+v %s", r, r.Metadata)
	}
}

// Two workers race for the same job: exactly one gets it, and a full run
// by concurrent workers processes every activity exactly once.
func TestLeaseJob_TwoWorkersNeverShareAJob(t *testing.T) {
	e := newVTEnv(t)

	for round := range 20 {
		id := e.valueCheckJob(ValueCheckJobParams{})
		var wg sync.WaitGroup
		start := make(chan struct{})
		got := make([]*LeaseJob, 2)
		errs := make([]error, 2)
		for i := range 2 {
			wg.Go(func() {
				<-start
				got[i], errs[i] = e.db.claimLeaseJob(e.ctx, []string{"w-a", "w-b"}[i], []string{JobTypeValueCheck}, time.Minute, []string{e.user})
			})
		}
		close(start)
		wg.Wait()
		if errs[0] != nil || errs[1] != nil {
			t.Fatalf("round %d: claim errors %v %v", round, errs[0], errs[1])
		}
		if (got[0] == nil) == (got[1] == nil) {
			t.Fatalf("round %d: claims a=%v b=%v, want exactly one", round, got[0] != nil, got[1] != nil)
		}
		e.exec(`DELETE FROM background_jobs WHERE id = $1`, id)
	}

	ids := e.bareActivities(120)
	id := e.valueCheckJob(ValueCheckJobParams{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	ran := map[string]bool{}
	for _, w := range []string{"w-a", "w-b"} {
		wg.Go(func() {
			// Each worker keeps trying until the job is finished.
			for range 50 {
				j, err := e.db.claimLeaseJob(e.ctx, w, []string{JobTypeValueCheck}, time.Minute, []string{e.user})
				if err != nil {
					t.Errorf("%s claim: %v", w, err)
					return
				}
				if j == nil {
					if e.jobRow(id).Status != "running" {
						return
					}
					time.Sleep(10 * time.Millisecond)
					continue
				}
				mu.Lock()
				ran[w] = true
				mu.Unlock()
				if err := e.db.RunValueCheckJob(e.ctx, j, w, time.Minute); err != nil {
					t.Errorf("%s run: %v", w, err)
				}
				return
			}
		})
	}
	wg.Wait()
	if len(ran) != 1 {
		t.Fatalf("workers that ran the job: %v", ran)
	}
	r := e.jobRow(id)
	c := e.jobCounts(id)
	if r.Status != "completed" || r.Progress != 120 || r.Total != 120 || c.Processed != 120 || c.Errors != 0 {
		t.Fatalf("job %+v counts %+v", r, c)
	}
	if got := e.checkedActivities(); len(got) != len(ids) {
		t.Fatalf("checked %d of %d activities", len(got), len(ids))
	}
}

// A worker that crashed after storing its cursor is taken over once its
// lease expires; the new worker continues after the cursor.
func TestLeaseJob_ResumeFromCursorAfterCrash(t *testing.T) {
	e := newVTEnv(t)
	ids := e.bareActivities(120)
	id := e.valueCheckJob(ValueCheckJobParams{})

	a := e.claim("w-a", time.Minute)
	if a == nil {
		t.Fatalf("no claim")
	}
	// Worker a processes the first batch and stores its cursor, then dies.
	for _, act := range ids[:50] {
		e.apply(act, TotalsOptions{Bulk: true})
	}
	meta, _ := json.Marshal(valueCheckJobMetadata{ValueCheck: &ValueCheckJobCounts{Processed: 50}})
	if err := e.db.AdvanceLeaseJobMetadata(e.ctx, id, "w-a", ids[49], 50, meta, time.Minute); err != nil {
		t.Fatalf("advance: %v", err)
	}
	// Before the lease expires nobody takes over.
	if b := e.claim("w-b", time.Minute); b != nil {
		t.Fatalf("live lease taken over")
	}
	e.expireLease(id)
	b := e.claim("w-b", time.Minute)
	if b == nil || b.Cursor != ids[49] || b.ProgressCurrent != 50 {
		t.Fatalf("takeover: %+v", b)
	}
	// Remove the cache rows a wrote, so the activities b checks are visible.
	e.exec(`DELETE FROM activity_value_check_cache WHERE user_id = $1`, e.user)
	if err := e.db.RunValueCheckJob(e.ctx, b, "w-b", time.Minute); err != nil {
		t.Fatalf("run b: %v", err)
	}
	checked := e.checkedActivities()
	for i, act := range ids {
		if checked[act] != (i >= 50) {
			t.Fatalf("activity %d checked=%v after resume", i, checked[act])
		}
	}
	r, c := e.jobRow(id), e.jobCounts(id)
	if r.Status != "completed" || r.Progress != 120 || c.Processed != 120 || r.Cursor != ids[119] {
		t.Fatalf("job %+v counts %+v", r, c)
	}
}

// A worker whose lease was taken over stops at its next lease renewal and
// writes nothing to the job row.
func TestLeaseJob_LostLeaseStopsWorker(t *testing.T) {
	e := newVTEnv(t)
	e.bareActivities(120)
	id := e.valueCheckJob(ValueCheckJobParams{})

	a := e.claim("w-a", time.Minute)
	e.expireLease(id)
	if b := e.claim("w-b", time.Minute); b == nil {
		t.Fatalf("no takeover")
	}
	err := e.db.RunValueCheckJob(e.ctx, a, "w-a", time.Minute)
	if !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("run a: %v, want ErrLeaseLost", err)
	}
	r := e.jobRow(id)
	if r.Status != "running" || r.LockedBy != "w-b" || r.Cursor != "" || r.Progress != 0 || r.Total != 0 {
		t.Fatalf("job row touched by the lost worker: %+v", r)
	}
	// a stopped at the latest after its first batch.
	if n := len(e.checkedActivities()); n > valueCheckJobBatch {
		t.Fatalf("lost worker checked %d activities", n)
	}
}

func TestLeaseJob_InvalidParamsFail(t *testing.T) {
	e := newVTEnv(t)
	other := vcUser(t, e.ctx, e.pool)
	id := e.valueCheckJob(ValueCheckJobParams{UserID: other})
	a := e.claim("w-a", time.Minute)
	if err := e.db.RunValueCheckJob(e.ctx, a, "w-a", time.Minute); err != nil {
		t.Fatalf("run: %v", err)
	}
	if r := e.jobRow(id); r.Status != "failed" {
		t.Fatalf("job %+v", r)
	}
}

// --- value_check dry run --------------------------------------------------------

// vtSnapshot is the user-visible state a dry run must not change: decision
// rows, governed activity columns, value transitions and the derived
// recompute queue. The check cache is regenerable and not part of it.
type vtSnapshot struct {
	Decisions, Activities, Transitions, Queue string
	DecisionRows                              int
}

func (e *vtEnv) snapshot() vtSnapshot {
	e.t.Helper()
	var s vtSnapshot
	if err := e.pool.QueryRow(e.ctx, `
		SELECT count(*), COALESCE(md5(string_agg(d::text, '|' ORDER BY d.activity_id, d.metric)), '')
		FROM activity_value_decisions d WHERE d.user_id = $1`, e.user).Scan(&s.DecisionRows, &s.Decisions); err != nil {
		e.t.Fatalf("snapshot decisions: %v", err)
	}
	if err := e.pool.QueryRow(e.ctx, `
		SELECT COALESCE(md5(string_agg(concat_ws(',', a.id, a.distance_m, a.elevation_gain_m, a.elevation_loss_m,
		                                    a.moving_time_s, a.avg_speed_ms, a.max_speed_ms,
		                                    a.distance_source, a.elevation_source, a.streams_rev), '|' ORDER BY a.id)), '')
		FROM activities a WHERE a.user_id = $1`, e.user).Scan(&s.Activities); err != nil {
		e.t.Fatalf("snapshot activities: %v", err)
	}
	if err := e.pool.QueryRow(e.ctx, `
		SELECT COALESCE(md5(string_agg(t::text, '|' ORDER BY t.activity_id, t.metric)), '')
		FROM activity_value_transitions t WHERE t.user_id = $1`, e.user).Scan(&s.Transitions); err != nil {
		e.t.Fatalf("snapshot transitions: %v", err)
	}
	if err := e.pool.QueryRow(e.ctx, `
		SELECT COALESCE(md5(string_agg(q::text, '|' ORDER BY q.activity_id)), '')
		FROM activity_derived_recompute_queue q WHERE q.user_id = $1`, e.user).Scan(&s.Queue); err != nil {
		e.t.Fatalf("snapshot queue: %v", err)
	}
	return s
}

// runValueCheck inserts a value_check job with p, runs it to its end on
// one worker and returns its id.
func (e *vtEnv) runValueCheck(p ValueCheckJobParams, worker string) string {
	e.t.Helper()
	id := e.valueCheckJob(p)
	j := e.claim(worker, time.Minute)
	if j == nil || j.ID != id {
		e.t.Fatalf("claim %s: %+v", id, j)
	}
	if err := e.db.RunValueCheckJob(e.ctx, j, worker, time.Minute); err != nil {
		e.t.Fatalf("run %s: %v", worker, err)
	}
	return id
}

// countStreamLoads counts the streams loadValueCheckStream reads until the
// test ends; the returned func reads the count so far.
func countStreamLoads(t *testing.T) func() int {
	t.Helper()
	var mu sync.Mutex
	n := 0
	valueCheckStreamLoadHook = func(string) {
		mu.Lock()
		n++
		mu.Unlock()
	}
	t.Cleanup(func() { valueCheckStreamLoadHook = nil })
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return n
	}
}

func TestValueCheckJob_DryRunWritesNothingAndCounts(t *testing.T) {
	e := newVTEnv(t)
	e.setSwitch(true)
	ref := vtReference(t, vtDefaultHike())

	// Stored, never checked file values (as left by an import before the
	// check existed).
	stored := func(a vtAct, f *FileTotals) string {
		id := e.activity(a)
		e.apply(id, TotalsOptions{File: f, SkipCheck: true})
		return id
	}
	// 3 × impossible distance → auto.
	for range 3 {
		stored(vtAct{}, vtImpossibleDistance(ref))
	}
	// 2 × plausible → nothing.
	for range 2 {
		stored(vtAct{}, vtPlausible(ref))
	}
	// strict device, notable distance → device_rule.
	strict := vcDevice(t, e.ctx, e.pool, e.user)
	e.setRule(strict, valuecheck.MetricDistance, valuecheck.PolicyStrict)
	stored(vtAct{deviceID: strict}, vtNotableDistance(ref))
	// trust device, impossible distance → hint only.
	trust := vcDevice(t, e.ctx, e.pool, e.user)
	e.setRule(trust, valuecheck.MetricDistance, valuecheck.PolicyTrust)
	stored(vtAct{deviceID: trust}, vtImpossibleDistance(ref))
	// An auto decision whose file value is plausible now → removal.
	rm := e.activity(vtAct{})
	e.apply(rm, TotalsOptions{File: vtImpossibleDistance(ref)})
	e.apply(rm, TotalsOptions{File: vtPlausible(ref), SkipCheck: true})
	if d := e.rows(rm)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
		t.Fatalf("setup removal: %s", vtDecision(d))
	}
	if got := e.checkedActivities(); len(got) != 1 || !got[rm] {
		t.Fatalf("setup cache rows %v, want only the removal's", got)
	}
	loads := countStreamLoads(t)

	before := e.snapshot()
	id := e.runValueCheck(ValueCheckJobParams{DryRun: true}, "w-a")
	if after := e.snapshot(); after != before {
		t.Fatalf("dry run wrote:\nbefore %+v\nafter  %+v", before, after)
	}
	// The dry run stored the check results it computed (regenerable).
	if got := e.checkedActivities(); len(got) != 8 {
		t.Fatalf("dry run cached %d activities, want 8", len(got))
	}
	if loads() == 0 {
		t.Fatal("cold dry run read no stream")
	}
	c := e.jobCounts(id)
	want := ValueCheckMetricCounts{Auto: 3, DeviceRule: 1, Hints: 1, NewHints: 1, Removals: 1}
	if !c.DryRun || c.Processed != 8 || c.Errors != 0 || c.Activities != want {
		t.Fatalf("dry run counts %+v", c)
	}
	// At least the 3 auto and the device_rule decisions and the removal
	// change the distance.
	if c.Changed < 5 {
		t.Fatalf("dry run changed %d, want >= 5", c.Changed)
	}
	if c.Metrics[valuecheck.MetricDistance] != want {
		t.Fatalf("distance counts %+v", c.Metrics[valuecheck.MetricDistance])
	}
	if r := e.jobRow(id); r.Status != "completed" || r.Progress != 8 || r.Total != 8 {
		t.Fatalf("dry run job %+v", r)
	}
	e.exec(`DELETE FROM background_jobs WHERE id = $1`, id)

	// A second dry run on the warm cache reads no stream and counts the
	// same.
	warm := loads()
	id = e.runValueCheck(ValueCheckJobParams{DryRun: true}, "w-a2")
	if n := loads() - warm; n != 0 {
		t.Fatalf("warm dry run read %d streams", n)
	}
	if c2 := e.jobCounts(id); c2.Activities != c.Activities || c2.Changed != c.Changed {
		t.Fatalf("warm dry run counts %+v, first %+v", c2, c)
	}
	e.exec(`DELETE FROM background_jobs WHERE id = $1`, id)

	// The real run decides what the dry run announced, without reading a
	// stream in the job (the stream_recompute job it queues is separate).
	warm = loads()
	id = e.runValueCheck(ValueCheckJobParams{}, "w-b")
	if n := loads() - warm; n != 0 {
		t.Fatalf("real run after a warm dry run read %d streams", n)
	}
	rc := e.jobCounts(id)
	if rc.DryRun || rc.Processed != 8 || rc.Errors != 0 || rc.Activities != want || rc.Changed != c.Changed {
		t.Fatalf("run counts %+v, dry run changed %d", rc, c.Changed)
	}
	if d := e.rows(rm)[valuecheck.MetricDistance]; d.Decision != nil {
		t.Fatalf("removal not applied: %s", vtDecision(d))
	}
	// A dry run after the real run finds nothing left to change; the hint
	// is still shown but no longer new.
	e.exec(`DELETE FROM background_jobs WHERE id = $1`, id)
	id = e.runValueCheck(ValueCheckJobParams{DryRun: true}, "w-c")
	c3 := e.jobCounts(id)
	if c3.Activities != (ValueCheckMetricCounts{Hints: 1}) || c3.Changed != 0 {
		t.Fatalf("dry run after the real run counts %+v", c3)
	}
}

// A cached result from before the speed summary is completed by a dry run
// (the stream is read once); the next dry run reads no stream for it.
func TestValueCheckJob_DryRunCompletesSpeedSummary(t *testing.T) {
	e := newVTEnv(t)
	e.setSwitch(true)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
	e.exec(`UPDATE activity_value_check_cache SET result = result - 'speeds' WHERE activity_id = $1`, id)
	e.exec(`UPDATE activities SET max_speed_ms = 99 WHERE id = $1`, id)
	loads := countStreamLoads(t)

	before := e.snapshot()
	job := e.runValueCheck(ValueCheckJobParams{DryRun: true}, "w-a")
	if n := loads(); n != 1 {
		t.Fatalf("dry run read %d streams, want 1", n)
	}
	if !e.cachedSpeeds(id) {
		t.Fatal("dry run did not complete the cache row with the speed summary")
	}
	if e.snapshot() != before {
		t.Fatal("dry run wrote user-visible state")
	}
	// The planned maximum speed differs from the drifted column.
	if c := e.jobCounts(job); c.Changed != 1 {
		t.Fatalf("dry run counts %+v", c)
	}
	e.exec(`DELETE FROM background_jobs WHERE id = $1`, job)
	e.runValueCheck(ValueCheckJobParams{DryRun: true}, "w-b")
	if n := loads(); n != 1 {
		t.Fatalf("second dry run read %d more streams", n-1)
	}
}

// The activity filter limits the run to the user's listed activities;
// another user's activity id in the filter is never touched.
func TestValueCheckJob_ActivityFilterStaysWithinUser(t *testing.T) {
	e := newVTEnv(t)
	ids := e.bareActivities(3)
	o := &vtEnv{t: t, ctx: e.ctx, pool: e.pool, db: e.db, user: vcUser(t, e.ctx, e.pool)}
	foreign := o.bareActivities(1)[0]

	id := e.valueCheckJob(ValueCheckJobParams{ActivityIDs: []string{ids[1], foreign}})
	j := e.claim("w-a", time.Minute)
	if err := e.db.RunValueCheckJob(e.ctx, j, "w-a", time.Minute); err != nil {
		t.Fatalf("run: %v", err)
	}
	checked := e.checkedActivities()
	if len(checked) != 1 || !checked[ids[1]] {
		t.Fatalf("checked %v", checked)
	}
	if len(o.checkedActivities()) != 0 {
		t.Fatalf("foreign activity checked")
	}
	if r := e.jobRow(id); r.Status != "completed" || r.Total != 1 || r.Progress != 1 {
		t.Fatalf("job %+v", r)
	}
}

// --- transient failures -----------------------------------------------------------

func setValueCheckFault(t *testing.T, f func(stage string) error) {
	t.Helper()
	valueCheckJobFaultHook = f
	t.Cleanup(func() { valueCheckJobFaultHook = nil })
}

func (e *vtEnv) leaseState(id string) (lockedBy string, leaseInFuture bool, errText string) {
	e.t.Helper()
	var locked, errT *string
	if err := e.pool.QueryRow(e.ctx, `
		SELECT locked_by, COALESCE(lease_until > NOW(), false), error FROM background_jobs WHERE id = $1`, id).
		Scan(&locked, &leaseInFuture, &errT); err != nil {
		e.t.Fatalf("lease state: %v", err)
	}
	return strOrEmpty(locked), leaseInFuture, strOrEmpty(errT)
}

func TestIsTransientDBError(t *testing.T) {
	cases := map[string]struct {
		err  error
		want bool
	}{
		"serialization": {&pgconn.PgError{Code: "40001"}, true},
		"deadlock":      {&pgconn.PgError{Code: "40P01"}, true},
		"lock timeout":  {&pgconn.PgError{Code: "55P03"}, true},
		"stmt timeout":  {&pgconn.PgError{Code: "57014"}, true},
		"admin stop":    {&pgconn.PgError{Code: "57P01"}, true},
		"too many conn": {&pgconn.PgError{Code: "53300"}, true},
		"conn failure":  {&pgconn.PgError{Code: "08006"}, true},
		"bad uuid":      {&pgconn.PgError{Code: "22P02"}, false},
		"undefined col": {&pgconn.PgError{Code: "42703"}, false},
		"deadline":      {fmt.Errorf("list: %w", context.DeadlineExceeded), true},
		"network":       {fmt.Errorf("list: %w", &net.OpError{Op: "read", Err: errors.New("connection reset")}), true},
		"cut off":       {fmt.Errorf("list: %w", io.ErrUnexpectedEOF), true},
		"no rows":       {pgx.ErrNoRows, false},
		"other":         {errors.New("boom"), false},
	}
	for name, c := range cases {
		if got := IsTransientDBError(c.err); got != c.want {
			t.Errorf("%s: got %v want %v", name, got, c.want)
		}
	}
}

// A transient failure releases the job with its cursor intact and a
// backoff; after the backoff another worker resumes from the cursor.
func TestValueCheckJob_TransientFailureReleasesAndResumes(t *testing.T) {
	e := newVTEnv(t)
	ids := e.bareActivities(120)
	id := e.valueCheckJob(ValueCheckJobParams{})

	lists := 0
	setValueCheckFault(t, func(stage string) error {
		if stage == "list" {
			lists++
			if lists == 2 {
				return &pgconn.PgError{Code: "40001", Message: "could not serialize access"}
			}
		}
		return nil
	})
	a := e.claim("w-a", time.Minute)
	if err := e.db.RunValueCheckJob(e.ctx, a, "w-a", time.Minute); err != nil {
		t.Fatalf("run a: %v", err)
	}
	r := e.jobRow(id)
	locked, future, _ := e.leaseState(id)
	if r.Status != "running" || locked != "" || !future || r.Cursor != ids[49] || r.Progress != 50 {
		t.Fatalf("after transient failure: %+v locked=%q future=%v", r, locked, future)
	}
	if n := LeaseJobRetries(r.Metadata); n != 1 {
		t.Fatalf("retries %d", n)
	}
	// The backoff holds the job back.
	if j := e.claim("w-b", time.Minute); j != nil {
		t.Fatalf("claimed during backoff")
	}
	e.expireLease(id)
	b := e.claim("w-b", time.Minute)
	if b == nil || b.Cursor != ids[49] || b.ProgressCurrent != 50 {
		t.Fatalf("resume: %+v", b)
	}
	if err := e.db.RunValueCheckJob(e.ctx, b, "w-b", time.Minute); err != nil {
		t.Fatalf("run b: %v", err)
	}
	r, c := e.jobRow(id), e.jobCounts(id)
	if r.Status != "completed" || r.Progress != 120 || c.Processed != 120 || c.Errors != 0 {
		t.Fatalf("job %+v counts %+v", r, c)
	}
	if n := LeaseJobRetries(r.Metadata); n != 0 {
		t.Fatalf("retries not reset by progress: %d", n)
	}
	if got := e.checkedActivities(); len(got) != 120 {
		t.Fatalf("checked %d", len(got))
	}
}

// Consecutive transient failures beyond the budget fail the job; a
// non-transient error fails it at once.
func TestValueCheckJob_TransientBudgetExhaustedFails(t *testing.T) {
	e := newVTEnv(t)
	e.bareActivities(3)
	id := e.valueCheckJob(ValueCheckJobParams{})
	setValueCheckFault(t, func(string) error {
		return &net.OpError{Op: "read", Err: errors.New("connection reset")}
	})
	for attempt := 1; attempt <= leaseJobMaxRetries+1; attempt++ {
		e.expireLease(id)
		j := e.claim("w-"+strconv.Itoa(attempt), time.Minute)
		if j == nil {
			t.Fatalf("attempt %d: no claim", attempt)
		}
		if err := e.db.RunValueCheckJob(e.ctx, j, j.LockedBy, time.Minute); err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		r := e.jobRow(id)
		if attempt <= leaseJobMaxRetries {
			if r.Status != "running" || LeaseJobRetries(r.Metadata) != attempt {
				t.Fatalf("attempt %d: %+v retries %d", attempt, r, LeaseJobRetries(r.Metadata))
			}
			continue
		}
		_, _, errText := e.leaseState(id)
		if r.Status != "failed" || !strings.Contains(errText, "giving up after 5 transient failures") {
			t.Fatalf("after budget: %+v %q", r, errText)
		}
	}

	// Non-transient: failed at once.
	e.exec(`DELETE FROM background_jobs WHERE id = $1`, id)
	id = e.valueCheckJob(ValueCheckJobParams{})
	setValueCheckFault(t, func(string) error { return &pgconn.PgError{Code: "42703", Message: "column does not exist"} })
	j := e.claim("w-x", time.Minute)
	if err := e.db.RunValueCheckJob(e.ctx, j, "w-x", time.Minute); err != nil {
		t.Fatalf("run: %v", err)
	}
	if r := e.jobRow(id); r.Status != "failed" {
		t.Fatalf("non-transient: %+v", r)
	}
}

// A sweep can have read the queue before account deletion removed its jobs.
func TestLeaseJob_AccountDeletedAfterSweep(t *testing.T) {
	e := newVTEnv(t)
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(e.ctx) //nolint:errcheck
	if _, err := tx.Exec(e.ctx, `DELETE FROM users WHERE id=$1`, e.user); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, started, err := e.db.insertUserLeaseJob(e.ctx, e.user, JobTypeCountingRefresh)
		if err == nil && started {
			err = errors.New("started a job for a deleted account")
		}
		done <- err
	}()
	waitUntilBlocked(t, e.pool, int32(tx.Conn().PgConn().PID()), "")
	if err := tx.Commit(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A sweep skips an account marked for purge without waiting for the
// transaction removing its data.
func TestLeaseJob_SweepSkipsPurgingAccount(t *testing.T) {
	e := newVTEnv(t)
	e.exec(`UPDATE users SET deleted_at=now(), is_active=false WHERE id=$1`, e.user)
	if err := claimUserPurge(e.ctx, e.pool, e.user, false); err != nil {
		t.Fatal(err)
	}
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(e.ctx) //nolint:errcheck
	if _, err := tx.Exec(e.ctx, `SELECT FROM users WHERE id=$1 FOR UPDATE`, e.user); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(e.ctx, 2*time.Second)
	defer cancel()
	if _, started, err := e.db.insertUserLeaseJob(ctx, e.user, JobTypeCountingRefresh); err != nil || started {
		t.Fatalf("job started %t, %v", started, err)
	}
}
