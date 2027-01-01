package database

import (
	"errors"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Queued re-checks after a change of a check input. The stream_recompute
// job that drains the queue lives in the handler package; recheckDrain
// runs its database part: the re-check of every queued row that asks for
// one, then the row is finished as if the derived recompute had run.

// recheckRow is the queue row of an activity.
type recheckRow struct {
	Recheck, Derived, Bulk bool
}

func recheckLoad(e *vtEnv, id string) (recheckRow, bool) {
	e.t.Helper()
	var r recheckRow
	err := e.pool.QueryRow(e.ctx, `
		SELECT recheck_totals, recompute_derived, bulk
		FROM activity_derived_recompute_queue WHERE activity_id = $1`, id).Scan(&r.Recheck, &r.Derived, &r.Bulk)
	if err != nil {
		return r, false
	}
	return r, true
}

// recheckQueued asserts a pending re-check row for each id.
func recheckQueued(e *vtEnv, bulk bool, ids ...string) {
	e.t.Helper()
	for _, id := range ids {
		r, ok := recheckLoad(e, id)
		if !ok || !r.Recheck || r.Bulk != bulk {
			e.t.Fatalf("queue row of %s = %+v (exists %v), want a re-check with bulk %v", id, r, ok, bulk)
		}
	}
}

// recheckDrain re-checks the user's queued rows and finishes them, then
// ends the user's stream_recompute jobs as the job would; it returns the
// number of re-checks and fails on any error.
func recheckDrain(e *vtEnv) int {
	e.t.Helper()
	n := 0
	for range 100 {
		items, err := e.db.ClaimDerivedRecompute(e.ctx, e.user, 50, nil)
		if err != nil {
			e.t.Fatalf("claim: %v", err)
		}
		if len(items) == 0 {
			e.exec(`DELETE FROM background_jobs WHERE user_id = $1 AND job_type = $2`, e.user, JobTypeStreamRecompute)
			return n
		}
		for _, it := range items {
			if it.RecheckTotals {
				if _, err := e.db.RecheckQueuedTotals(e.ctx, it); err != nil {
					e.t.Fatalf("re-check %s: %v", it.ActivityID, err)
				}
				n++
			}
			if _, err := e.db.FinishDerivedRecompute(e.ctx, it, ""); err != nil {
				e.t.Fatalf("finish %s: %v", it.ActivityID, err)
			}
		}
	}
	e.t.Fatal("queue keeps refilling")
	return n
}

func newRecheckEnv(t *testing.T) *vtEnv {
	e := newVTEnv(t)
	drqCleanupJobs(e)
	return e
}

func TestValueRecheck_LiftRejectAndRestore(t *testing.T) {
	e := newRecheckEnv(t)
	e.setSwitch(true)
	ref := vtReference(t, vtDefaultHike())
	// A sibling backs the recorded elevation once the lift is gone.
	id, _ := e.backedActivity(vtAct{})

	// A lift over the whole climb removes the recorded ascent from the check.
	var liftID string
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, rejected_by_user)
		VALUES ($1, $2, $3, 3000, 300, false) RETURNING id`,
		id, vtStart, vtStart.Add(3000*time.Second)).Scan(&liftID); err != nil {
		t.Fatalf("insert lift: %v", err)
	}
	e.apply(id, TotalsOptions{File: vtFile(ref.GPS, ref.Gain/3, ref.Loss/3, ref.Moving)})
	if vtDecision(e.rows(id)[valuecheck.MetricElevation]) == "auto/recording" {
		t.Fatal("lift did not change the elevation check")
	}
	recheckDrain(e)

	if err := e.db.RejectLiftCandidate(e.ctx, e.user, liftID, id); err != nil {
		t.Fatalf("reject: %v", err)
	}
	recheckQueued(e, false, id)
	if n := drqRunningJobs(e); n != 1 {
		t.Fatalf("running stream_recompute jobs = %d, want 1", n)
	}
	if n := recheckDrain(e); n != 1 {
		t.Fatalf("re-checks = %d, want 1", n)
	}
	after, cols := e.rows(id)[valuecheck.MetricElevation], e.cols(id)
	if vtDecision(after) != "auto/recording" || !vtNear(cols.ElevationGainM, ref.Gain) {
		t.Fatalf("after reject: %s gain %v want %v", vtDecision(after), cols.ElevationGainM, ref.Gain)
	}

	// Restoring the lift re-evaluates again.
	if _, _, err := e.db.RestoreLiftCandidate(e.ctx, e.user, liftID); err != nil {
		t.Fatalf("restore: %v", err)
	}
	recheckQueued(e, false, id)
	recheckDrain(e)
	if got := e.rows(id)[valuecheck.MetricElevation]; vtDecision(got) == "auto/recording" {
		t.Fatalf("after restore the auto decision persists: %s", vtDecision(got))
	}
}

func TestValueRecheck_IndoorChange(t *testing.T) {
	e := newRecheckEnv(t)
	e.setSwitch(true)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
	if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
		t.Fatalf("setup: %s", vtDecision(d))
	}
	recheckDrain(e)

	// A title change is no check input: nothing queued.
	title := "renamed"
	if _, err := e.db.UpdateActivity(e.ctx, id, e.user, &model.ActivityUpdate{Title: &title}); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if _, ok := recheckLoad(e, id); ok {
		t.Fatal("a title change queued a re-check")
	}

	indoor := true
	if _, err := e.db.UpdateActivity(e.ctx, id, e.user, &model.ActivityUpdate{IsIndoor: &indoor}); err != nil {
		t.Fatalf("update: %v", err)
	}
	recheckQueued(e, false, id)
	recheckDrain(e)
	d := e.rows(id)[valuecheck.MetricDistance]
	if d.Decision != nil || d.Verdict != valuecheck.VerdictUnknown {
		t.Fatalf("indoor: %s %s", vtDecision(d), d.Verdict)
	}
	if c := e.cols(id); !vtNear(c.DistanceM, ref.GPS*0.5) {
		t.Fatalf("distance column %v want file value", c.DistanceM)
	}

	// Setting the same flag again changes no check input.
	if _, err := e.db.UpdateActivity(e.ctx, id, e.user, &model.ActivityUpdate{IsIndoor: &indoor}); err != nil {
		t.Fatalf("update again: %v", err)
	}
	if _, ok := recheckLoad(e, id); ok {
		t.Fatal("an unchanged flag queued a re-check")
	}
}

// The sport decides which of two power channels applies. A change between a
// sport on foot and another one recomputes the derived results, even when the
// totals stay as they are.
func TestValueRecheck_SportOnFootRecomputesDerived(t *testing.T) {
	e := newRecheckEnv(t)
	id := e.activity(vtAct{})
	for _, c := range []struct {
		sport  string
		derive bool
	}{{"hiking", false}, {"running", false}, {"cycling", true}, {"swimming", false}, {"walking", true}} {
		if _, err := e.pool.Exec(e.ctx, `DELETE FROM activity_derived_recompute_queue WHERE activity_id = $1`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := e.db.UpdateActivity(e.ctx, id, e.user, &model.ActivityUpdate{SportType: &c.sport}); err != nil {
			t.Fatalf("%s: %v", c.sport, err)
		}
		var derive bool
		if err := e.pool.QueryRow(e.ctx, `SELECT COALESCE(bool_or(recompute_derived), false)
			FROM activity_derived_recompute_queue WHERE activity_id = $1`, id).Scan(&derive); err != nil {
			t.Fatal(err)
		}
		if derive != c.derive {
			t.Errorf("change to %s: derived results queued = %v, want %v", c.sport, derive, c.derive)
		}
	}
}

// vtGroupWithDecision builds a group of own and a faster sibling, with
// own's distance decided from the sibling.
func vtGroupWithDecision(t *testing.T, e *vtEnv) (own, sib, groupID string, ref vtRef) {
	t.Helper()
	h := vtDefaultHike()
	ref = vtReference(t, h)
	own = e.activity(vtAct{deviceID: vcDevice(t, e.ctx, e.pool, e.user)})
	sh := h
	sh.SpeedMS = 1.4
	sib = e.activity(vtAct{deviceID: vcDevice(t, e.ctx, e.pool, e.user), hike: sh})
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, e.user).Scan(&groupID); err != nil {
		t.Fatalf("group: %v", err)
	}
	e.exec(`INSERT INTO recording_group_members (group_id, activity_id, is_fused)
	        SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, groupID, []string{own, sib})
	e.apply(own, TotalsOptions{File: vtPlausible(ref)})
	e.apply(own, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGroup, SourceActivityID: sib}})
	if !vtNear(e.cols(own).DistanceM, vtReference(t, sh).GPS) {
		t.Fatal("setup: group distance not applied")
	}
	recheckDrain(e)
	return own, sib, groupID, ref
}

func vtAssertSourceUnavailable(t *testing.T, e *vtEnv, own string, ref vtRef) {
	t.Helper()
	d := e.rows(own)[valuecheck.MetricDistance]
	if d.Decision == nil || d.ReasonCode != valueReasonSourceUnavailable || d.ReviewState != valueReviewOpen {
		t.Fatalf("fallback: %s %q %q", vtDecision(d), d.ReasonCode, d.ReviewState)
	}
	if !vtNear(e.cols(own).DistanceM, ref.GPS) {
		t.Fatalf("file distance not restored: %v", e.cols(own).DistanceM)
	}
}

func TestValueRecheck_SiblingDelete(t *testing.T) {
	e := newRecheckEnv(t)
	own, sib, _, ref := vtGroupWithDecision(t, e)

	if err := e.db.DeleteActivity(e.ctx, e.user, sib); err != nil {
		t.Fatalf("delete sibling: %v", err)
	}
	recheckQueued(e, false, own)
	if n := recheckDrain(e); n != 1 {
		t.Fatalf("re-checks = %d, want 1", n)
	}
	vtAssertSourceUnavailable(t, e, own, ref)
}

func TestValueRecheck_DeleteSourceAndDependentTogether(t *testing.T) {
	e := newRecheckEnv(t)
	own, sib, _, _ := vtGroupWithDecision(t, e)
	keep := e.activity(vtAct{noStream: true})

	if n, err := e.db.DeleteActivities(e.ctx, e.user, []string{sib, own}); err != nil || n != 2 {
		t.Fatalf("delete both = %d, %v", n, err)
	}
	if n := e.srCountQueue(); n != 0 {
		t.Fatalf("%d queue rows after deleting source and dependent, want 0", n)
	}
	if _, ok := recheckLoad(e, keep); ok {
		t.Fatal("an unrelated activity was queued")
	}
}

func (e *vtEnv) srCountQueue() int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM activity_derived_recompute_queue WHERE user_id = $1`, e.user).Scan(&n); err != nil {
		e.t.Fatalf("count queue: %v", err)
	}
	return n
}

func TestValueRecheck_GroupDissolve(t *testing.T) {
	e := newRecheckEnv(t)
	own, sib, groupID, ref := vtGroupWithDecision(t, e)

	if err := e.db.DissolveRecordingGroup(e.ctx, e.user, groupID); err != nil {
		t.Fatalf("dissolve: %v", err)
	}
	recheckQueued(e, false, own, sib)
	if n := drqRunningJobs(e); n != 1 {
		t.Fatalf("running stream_recompute jobs = %d, want 1", n)
	}
	recheckDrain(e)
	vtAssertSourceUnavailable(t, e, own, ref)
}

// The input change and its queue rows commit together: a group whose
// insert fails leaves no row.
func TestValueRecheck_RollsBackWithTheInputChange(t *testing.T) {
	e := newRecheckEnv(t)
	a := e.activity(vtAct{noStream: true})
	b := e.activity(vtAct{noStream: true})

	if _, err := e.db.CreateRecordingGroup(e.ctx, e.user, []string{a, b}, "", ""); err != nil {
		t.Fatalf("create group: %v", err)
	}
	recheckQueued(e, false, a, b)
	recheckDrain(e)

	// a is a member already: the second group fails at the member insert
	// and rolls back; c gets no row.
	c := e.activity(vtAct{noStream: true})
	if _, err := e.db.CreateRecordingGroup(e.ctx, e.user, []string{c, a}, "", ""); err == nil {
		t.Fatal("second group with a member of the first: want an error")
	}
	if n := e.srCountQueue(); n != 0 {
		t.Fatalf("%d queue rows after the rolled-back group, want 0", n)
	}

	// Directly: a queued re-check in a rolled-back transaction is gone.
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := enqueueValueRecheckIDsTx(e.ctx, tx, []string{c}, false); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if err := tx.Rollback(e.ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := recheckLoad(e, c); ok {
		t.Fatal("re-check row survived the rollback")
	}
}

// A queued re-check survives the loss of its job (a crash after the
// commit): the sweep restores the job and the re-check runs then.
func TestValueRecheck_SurvivesLostJob(t *testing.T) {
	e := newRecheckEnv(t)
	e.setSwitch(true)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
	recheckDrain(e)

	skipStreamRecomputeJobInsert = func() bool { return true }
	t.Cleanup(func() { skipStreamRecomputeJobInsert = nil })
	indoor := true
	if _, err := e.db.UpdateActivity(e.ctx, id, e.user, &model.ActivityUpdate{IsIndoor: &indoor}); err != nil {
		t.Fatalf("update: %v", err)
	}
	skipStreamRecomputeJobInsert = nil
	if n := drqRunningJobs(e); n != 0 {
		t.Fatalf("running jobs = %d with the insert lost, want 0", n)
	}
	recheckQueued(e, false, id)
	if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
		t.Fatalf("re-checked without a job: %s", vtDecision(d))
	}

	if n, err := e.db.EnsureDerivedRecomputeJobs(e.ctx); err != nil || n < 1 {
		t.Fatalf("sweep = %d, %v; want the user's job", n, err)
	}
	if n := drqRunningJobs(e); n != 1 {
		t.Fatalf("running jobs = %d after the sweep, want 1", n)
	}
	recheckDrain(e)
	if d := e.rows(id)[valuecheck.MetricDistance]; d.Decision != nil {
		t.Fatalf("after the restored job: %s", vtDecision(d))
	}
}

// RecheckQueuedTotals records its outcome on the row: a change sets the
// derived recompute, no change deletes a re-check-only row, and a row
// re-enqueued since the claim keeps its re-check.
func TestRecheckQueuedTotals_RecordsOutcome(t *testing.T) {
	e := newRecheckEnv(t)
	e.setSwitch(true)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref), SkipCheck: true})
	recheckDrain(e)

	claim := func() DerivedRecomputeItem {
		t.Helper()
		tx, err := e.pool.Begin(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := enqueueValueRecheckIDsTx(e.ctx, tx, []string{id}, false); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(e.ctx); err != nil {
			t.Fatal(err)
		}
		items, err := e.db.ClaimDerivedRecompute(e.ctx, e.user, 10, nil)
		if err != nil || len(items) != 1 || !items[0].RecheckTotals || items[0].RecomputeDerived {
			t.Fatalf("claim = %+v, %v", items, err)
		}
		return items[0]
	}

	// The stored impossible value is corrected: the totals change.
	it := claim()
	derive, err := e.db.RecheckQueuedTotals(e.ctx, it)
	if err != nil || !derive {
		t.Fatalf("first re-check: derive %v, %v; want true", derive, err)
	}
	if r, ok := recheckLoad(e, id); !ok || r.Recheck || !r.Derived {
		t.Fatalf("row after a changing re-check = %+v (exists %v), want the derived recompute only", r, ok)
	}
	if _, err := e.db.FinishDerivedRecompute(e.ctx, it, ""); err != nil {
		t.Fatal(err)
	}

	// Nothing changes now: the re-check-only row is gone.
	it = claim()
	if derive, err := e.db.RecheckQueuedTotals(e.ctx, it); err != nil || derive {
		t.Fatalf("second re-check: derive %v, %v; want false", derive, err)
	}
	if _, ok := recheckLoad(e, id); ok {
		t.Fatal("row kept after a re-check without change")
	}

	// Re-enqueued during the run: the re-check stays requested.
	it = claim()
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := enqueueValueRecheckIDsTx(e.ctx, tx, []string{id}, false); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(e.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.RecheckQueuedTotals(e.ctx, it); err != nil {
		t.Fatal(err)
	}
	if r, ok := recheckLoad(e, id); !ok || !r.Recheck {
		t.Fatalf("re-enqueued row = %+v (exists %v), want the re-check kept", r, ok)
	}
	recheckDrain(e)

	// A deleted activity needs nothing.
	it = claim()
	e.exec(`DELETE FROM activities WHERE id = $1`, id)
	if derive, err := e.db.RecheckQueuedTotals(e.ctx, it); err != nil || derive {
		t.Fatalf("deleted activity: derive %v, %v", derive, err)
	}
}

// A derived recompute request and a re-check merge into one row; the
// derived request survives the re-check.
func TestValueRecheck_MergesWithDerivedRequest(t *testing.T) {
	e := newRecheckEnv(t)
	id := e.activity(vtAct{})
	e.apply(id, TotalsOptions{File: vtPlausible(vtReference(t, vtDefaultHike()))})
	recheckDrain(e)

	drqEnqueue(e, id, true)
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := enqueueValueRecheckIDsTx(e.ctx, tx, []string{id}, false); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(e.ctx); err != nil {
		t.Fatal(err)
	}
	if r, ok := recheckLoad(e, id); !ok || !r.Recheck || !r.Derived || r.Bulk {
		t.Fatalf("merged row = %+v (exists %v), want re-check, derived and non-bulk", r, ok)
	}
	items, err := e.db.ClaimDerivedRecompute(e.ctx, e.user, 10, nil)
	if err != nil || len(items) != 1 {
		t.Fatalf("claim = %+v, %v", items, err)
	}
	derive, err := e.db.RecheckQueuedTotals(e.ctx, items[0])
	if err != nil || !derive {
		t.Fatalf("re-check of a row with a derived request: derive %v, %v; want true", derive, err)
	}
	if r, ok := recheckLoad(e, id); !ok || r.Recheck || !r.Derived {
		t.Fatalf("row after re-check = %+v (exists %v), want the derived recompute only", r, ok)
	}
}

func TestMergeHWDevices_MovesValueRules(t *testing.T) {
	e := newRecheckEnv(t)
	src := vcDevice(t, e.ctx, e.pool, e.user)
	dst := vcDevice(t, e.ctx, e.pool, e.user)
	e.setRule(src, valuecheck.MetricDistance, valuecheck.PolicyStrict)
	e.setRule(src, valuecheck.MetricElevation, valuecheck.PolicyTrust)
	e.setRule(dst, valuecheck.MetricDistance, valuecheck.PolicyTrust)

	id := e.activity(vtAct{deviceID: src})
	e.exec(`INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin, rule_device_id)
	        VALUES ($1, $2, 'elevation', 'recording', 'device_rule', $3)`, id, e.user, src)

	if err := e.db.MergeHWDevices(e.ctx, e.user, src, dst); err != nil {
		t.Fatalf("merge: %v", err)
	}
	policy := map[string]string{}
	rows, err := e.pool.Query(e.ctx, `SELECT metric, policy FROM device_value_rules WHERE device_id = $1`, dst)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var m, p string
		if err := rows.Scan(&m, &p); err != nil {
			t.Fatal(err)
		}
		policy[m] = p
	}
	rows.Close()
	if len(policy) != 2 || policy["distance"] != "trust" || policy["elevation"] != "trust" {
		t.Fatalf("target rules %v (target must win on conflict)", policy)
	}
	var ruleDev string
	if err := e.pool.QueryRow(e.ctx, `SELECT rule_device_id FROM activity_value_decisions WHERE activity_id = $1 AND metric = 'elevation'`, id).Scan(&ruleDev); err != nil || ruleDev != dst {
		t.Fatalf("rule_device_id %q, %v; want %q", ruleDev, err, dst)
	}
	recheckQueued(e, true, id)
}

func TestMergeHWDevices_RechecksAffectedActivities(t *testing.T) {
	e := newRecheckEnv(t)
	e.setSwitch(false)
	ref := vtReference(t, vtDefaultHike())
	src := vcDevice(t, e.ctx, e.pool, e.user)
	dst := vcDevice(t, e.ctx, e.pool, e.user)
	id := e.activity(vtAct{deviceID: src})
	other := e.activity(vtAct{}) // no recording device: must stay untouched

	// Notable distance without any rule: no decision yet.
	e.apply(id, TotalsOptions{File: vtNotableDistance(ref)})
	e.apply(other, TotalsOptions{File: vtNotableDistance(ref)})
	if d := e.rows(id)[valuecheck.MetricDistance]; d.Decision != nil {
		t.Fatalf("setup: %s", vtDecision(d))
	}
	recheckDrain(e)
	e.setRule(src, valuecheck.MetricDistance, valuecheck.PolicyStrict)

	if err := e.db.MergeHWDevices(e.ctx, e.user, src, dst); err != nil {
		t.Fatalf("merge: %v", err)
	}
	recheckQueued(e, true, id)
	if _, ok := recheckLoad(e, other); ok {
		t.Fatal("an activity of another device was queued")
	}
	if n := drqRunningJobs(e); n != 1 {
		t.Fatalf("running stream_recompute jobs = %d, want 1", n)
	}
	recheckDrain(e)
	if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "device_rule/gps" || d.Decision.RuleDeviceID != dst {
		t.Fatalf("after merge: %s", vtDecision(d))
	}
	if d := e.rows(other)[valuecheck.MetricDistance]; d.Decision != nil {
		t.Fatalf("unrelated activity changed: %s", vtDecision(d))
	}
}

// A merge over many activities while a value_check job of the user runs
// queues every activity; no value_check job and no id list are stored.
func TestMergeHWDevices_ManyActivitiesWhileValueCheckRuns(t *testing.T) {
	e := newRecheckEnv(t)
	src := vcDevice(t, e.ctx, e.pool, e.user)
	dst := vcDevice(t, e.ctx, e.pool, e.user)
	e.setRule(dst, valuecheck.MetricDistance, valuecheck.PolicyTrust)
	const n = 230
	ids := make([]string, n)
	for i := range ids {
		ids[i] = e.activity(vtAct{deviceID: src, noStream: true})
	}
	running := e.valueCheckJob(ValueCheckJobParams{})

	if err := e.db.MergeHWDevices(e.ctx, e.user, src, dst); err != nil {
		t.Fatalf("merge: %v", err)
	}
	recheckQueued(e, true, ids...)
	var vcJobs int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM background_jobs WHERE user_id = $1 AND job_type = $2`,
		e.user, JobTypeValueCheck).Scan(&vcJobs); err != nil || vcJobs != 1 {
		t.Fatalf("value_check jobs = %d, %v; want only the running one (%s)", vcJobs, err, running)
	}
	if got := recheckDrain(e); got != n {
		t.Fatalf("re-checks = %d, want %d", got, n)
	}
	if q := e.srCountQueue(); q != 0 {
		t.Fatalf("%d queue rows left", q)
	}
}

// Deleting a device rule re-checks the activities with a device_rule
// decision of it: without the rule the decision counts as auto, so with the
// switch off an impossible value stays corrected and a
// notable one returns to the file value.
func TestDeleteDeviceValueRule_RechecksRuleDecisions(t *testing.T) {
	e := newRecheckEnv(t)
	e.setSwitch(false)
	ref := vtReference(t, vtDefaultHike())
	dev := vcDevice(t, e.ctx, e.pool, e.user)
	e.setRule(dev, valuecheck.MetricDistance, valuecheck.PolicyStrict)
	e.setRule(dev, valuecheck.MetricElevation, valuecheck.PolicyStrict)
	impossible := e.activity(vtAct{deviceID: dev})
	notable := e.activity(vtAct{deviceID: dev})
	plain := e.activity(vtAct{deviceID: dev})
	e.apply(impossible, TotalsOptions{File: vtImpossibleDistance(ref)})
	e.apply(notable, TotalsOptions{File: vtNotableDistance(ref)})
	e.apply(plain, TotalsOptions{File: vtPlausible(ref)})
	for _, id := range []string{impossible, notable} {
		if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "device_rule/gps" {
			t.Fatalf("setup %s: %s", id, vtDecision(d))
		}
	}
	recheckDrain(e)

	// The elevation rule has no decisions: nothing queued.
	if ok, err := e.db.DeleteDeviceValueRule(e.ctx, e.user, dev, valuecheck.MetricElevation); err != nil || !ok {
		t.Fatalf("delete elevation rule = %v, %v", ok, err)
	}
	if q := e.srCountQueue(); q != 0 {
		t.Fatalf("%d queue rows after deleting a rule without decisions", q)
	}

	if ok, err := e.db.DeleteDeviceValueRule(e.ctx, e.user, dev, valuecheck.MetricDistance); err != nil || !ok {
		t.Fatalf("delete distance rule = %v, %v", ok, err)
	}
	recheckQueued(e, true, impossible, notable)
	if _, ok := recheckLoad(e, plain); ok {
		t.Fatal("an activity without a decision of the rule was queued")
	}
	recheckDrain(e)
	if d := e.rows(impossible)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" || !vtNear(e.cols(impossible).DistanceM, ref.GPS) {
		t.Fatalf("impossible after rule delete: %s %v", vtDecision(d), e.cols(impossible).DistanceM)
	}
	if d := e.rows(notable)[valuecheck.MetricDistance]; d.Decision != nil || !vtNear(e.cols(notable).DistanceM, ref.GPS*1.2) {
		t.Fatalf("notable after rule delete: %s", vtDecision(d))
	}

	// A rule that does not exist: false, nothing queued.
	if ok, err := e.db.DeleteDeviceValueRule(e.ctx, e.user, dev, valuecheck.MetricDistance); err != nil || ok {
		t.Fatalf("second delete = %v, %v; want false", ok, err)
	}
}

// Deleting a device queues its activities when it has rules, and every
// activity with a decision citing it.
func TestDeleteHWDevice_RechecksAffectedActivities(t *testing.T) {
	e := newRecheckEnv(t)
	e.setSwitch(false)
	ref := vtReference(t, vtDefaultHike())
	dev := vcDevice(t, e.ctx, e.pool, e.user)
	bare := vcDevice(t, e.ctx, e.pool, e.user)
	e.setRule(dev, valuecheck.MetricDistance, valuecheck.PolicyStrict)
	ruled := e.activity(vtAct{deviceID: dev})
	e.apply(ruled, TotalsOptions{File: vtNotableDistance(ref)})
	plain := e.activity(vtAct{deviceID: bare})
	e.apply(plain, TotalsOptions{File: vtNotableDistance(ref)})
	recheckDrain(e)

	if ok, err := e.db.DeleteHWDevice(e.ctx, e.user, bare); err != nil || !ok {
		t.Fatalf("delete device without rules = %v, %v", ok, err)
	}
	if q := e.srCountQueue(); q != 0 {
		t.Fatalf("%d queue rows after deleting a device without rules", q)
	}
	other := vcUser(t, e.ctx, e.pool)
	if ok, err := e.db.DeleteHWDevice(e.ctx, other, dev); err != nil || ok {
		t.Fatalf("delete by another user = %v, %v; want false", ok, err)
	}

	if ok, err := e.db.DeleteHWDevice(e.ctx, e.user, dev); err != nil || !ok {
		t.Fatalf("delete device = %v, %v", ok, err)
	}
	recheckQueued(e, true, ruled)
	recheckDrain(e)
	if d := e.rows(ruled)[valuecheck.MetricDistance]; d.Decision != nil || !vtNear(e.cols(ruled).DistanceM, ref.GPS*1.2) {
		t.Fatalf("after device delete: %s", vtDecision(d))
	}
}

// The orphan device cleanup deletes a device no activity records with any
// more; a decision that still names it as rule device loses the reference,
// so its activity is queued for a re-check.
func TestDeleteOrphanDevices_RechecksRuleDecisions(t *testing.T) {
	e := newRecheckEnv(t)
	e.setSwitch(false)
	ref := vtReference(t, vtDefaultHike())
	dev := vcDevice(t, e.ctx, e.pool, e.user)
	now := vcDevice(t, e.ctx, e.pool, e.user)
	e.setRule(dev, valuecheck.MetricDistance, valuecheck.PolicyStrict)
	id := e.activity(vtAct{deviceID: dev})
	e.apply(id, TotalsOptions{File: vtNotableDistance(ref)})
	if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "device_rule/gps" || d.Decision.RuleDeviceID != dev {
		t.Fatalf("setup: %s", vtDecision(d))
	}
	// The activity is now recorded with another device; dev is orphaned.
	e.exec(`UPDATE activities SET recording_device_id = $2 WHERE id = $1`, id, now)
	e.exec(`DELETE FROM activity_sensors WHERE device_id = $1`, dev)
	recheckDrain(e)

	db := strictDB(t)
	n, err := db.DeleteOrphanDevices(e.ctx)
	if err != nil || n < 1 {
		t.Fatalf("DeleteOrphanDevices = %d, %v", n, err)
	}
	var left int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM devices WHERE id = ANY($1::uuid[])`, []string{dev, now}).Scan(&left); err != nil || left != 1 {
		t.Fatalf("devices left %d (%v), want only the one in use", left, err)
	}
	recheckQueued(e, true, id)
	recheckDrain(e)
	if d := e.rows(id)[valuecheck.MetricDistance]; d.Decision != nil || !vtNear(e.cols(id).DistanceM, ref.GPS*1.2) {
		t.Fatalf("after the cleanup: %s", vtDecision(d))
	}

	// Nothing orphaned: nothing deleted, nothing queued.
	if n, err := db.DeleteOrphanDevices(e.ctx); err != nil || n != 0 {
		t.Fatalf("second cleanup = %d, %v; want 0", n, err)
	}
	if q := e.srCountQueue(); q != 0 {
		t.Fatalf("%d queue rows after a cleanup without orphans", q)
	}
}

// A rule action that changes a check input queues the re-check like a
// manual update (watchValueCheckInputsTx); actions on other columns, and
// actions that leave the value as it was, queue nothing.
func TestValueRecheck_RuleChange(t *testing.T) {
	e := newRecheckEnv(t)
	e.setSwitch(true)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
	if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
		t.Fatalf("setup: %s", vtDecision(d))
	}
	recheckDrain(e)
	var indoorTag string
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO tags (user_id, name, color, text_color, category, is_system, system_code, is_auto)
		VALUES ($1, 'Indoor', '#3B82F6', '#FFFFFF', 'system', true, 'is_indoor', false)
		ON CONFLICT (user_id, name) DO UPDATE SET name = EXCLUDED.name, system_code = 'is_indoor'
		RETURNING id`, e.user).Scan(&indoorTag); err != nil {
		t.Fatalf("indoor tag: %v", err)
	}

	apply := func(field string, value any) {
		t.Helper()
		if _, err := e.db.ApplyRuleChange(e.ctx, e.user, id, field, value); err != nil {
			t.Fatalf("rule change %s: %v", field, err)
		}
	}
	queued := func(field string, value any) {
		t.Helper()
		apply(field, value)
		if r, ok := recheckLoad(e, id); !ok || !r.Recheck || r.Bulk {
			t.Fatalf("%s: queue row %+v (exists %v), want a single re-check", field, r, ok)
		}
		recheckDrain(e)
	}
	nothing := func(field string, value any) {
		t.Helper()
		apply(field, value)
		if _, ok := recheckLoad(e, id); ok {
			t.Fatalf("%s queued a re-check", field)
		}
	}

	nothing("hide_map", true)
	nothing("is_commute", true)
	nothing("set_name_template", "Rule title")

	queued("is_indoor", true)
	d := e.rows(id)[valuecheck.MetricDistance]
	if d.Decision != nil || d.Verdict != valuecheck.VerdictUnknown {
		t.Fatalf("indoor: %s %s", vtDecision(d), d.Verdict)
	}
	nothing("is_indoor", true)
	queued("is_indoor", false)
	if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
		t.Fatalf("outdoor again: %s", vtDecision(d))
	}
	queued("is_virtual", true)
	queued("is_virtual", false)

	// The system tag sets and clears is_indoor through its trigger.
	queued("add_tag", indoorTag)
	var indoor bool
	if err := e.pool.QueryRow(e.ctx, `SELECT is_indoor FROM activities WHERE id = $1`, id).Scan(&indoor); err != nil || !indoor {
		t.Fatalf("add_tag Indoor: is_indoor %v (%v)", indoor, err)
	}
	queued("remove_tag", indoorTag)

	queued("sport_type", "running")
	nothing("sport_type", "running")
	queued("sport_tuple", rules.SportTupleChange{SportType: "cycling", SubType: "mountain"})
	queued("sub_type", "road")

	// Another user's rule changes nothing and queues nothing.
	other := vcUser(t, e.ctx, e.pool)
	if _, err := e.db.ApplyRuleChange(e.ctx, other, id, "is_indoor", true); err != nil {
		t.Fatalf("foreign rule change: %v", err)
	}
	if _, ok := recheckLoad(e, id); ok {
		t.Fatal("a foreign rule change queued a re-check")
	}
}

// vtSystemTag returns the user's system tag name, creating it.
func vtSystemTag(e *vtEnv, name string) string {
	e.t.Helper()
	var systemCode *string
	known := map[string]string{
		"Indoor":   "is_indoor",
		"Pendeln":  "is_commute",
		"virtuell": "is_virtual",
		"E-Bike":   "is_electric",
	}
	if code, ok := known[name]; ok {
		systemCode = &code
	}
	var id string
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto, system_code)
		VALUES ($1, $2, '#3B82F6', '#FFFFFF', 'system', true, false, $3)
		ON CONFLICT (user_id, name) DO UPDATE SET name = EXCLUDED.name, system_code = COALESCE(tags.system_code, EXCLUDED.system_code)
		RETURNING id`, e.user, name, systemCode).Scan(&id); err != nil {
		e.t.Fatalf("system tag %s: %v", name, err)
	}
	return id
}

// vtPlainTag creates a tag that is no system tag and returns its id.
func vtPlainTag(e *vtEnv, name string) string {
	e.t.Helper()
	var id string
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO tags (user_id, name, is_system) VALUES ($1, $2, false) RETURNING id`,
		e.user, name).Scan(&id); err != nil {
		e.t.Fatalf("tag %s: %v", name, err)
	}
	return id
}

// The other writers of a check input (system modifier tags assigned,
// removed, merged into or cleaned up, and a sport conflict resolution)
// queue the re-check in their transaction, through the same helper as a
// manual update and a rule action.
func TestValueRecheck_TagAndSportConflictPaths(t *testing.T) {
	// Each subtest has its own user, so a failing path does not hide the
	// others.
	setup := func(t *testing.T) (e *vtEnv, indoorTag, virtualTag string, newAct func() string, none func(string, ...string)) {
		e = newRecheckEnv(t)
		e.setSwitch(true)
		indoorTag, virtualTag = vtSystemTag(e, "Indoor"), vtSystemTag(e, "virtuell")
		newAct = func() string {
			t.Helper()
			id := e.activity(vtAct{})
			recheckDrain(e)
			return id
		}
		none = func(what string, ids ...string) {
			t.Helper()
			for _, id := range ids {
				if r, ok := recheckLoad(e, id); ok {
					t.Fatalf("%s queued %+v for %s", what, r, id)
				}
			}
		}
		return e, indoorTag, virtualTag, newAct, none
	}

	t.Run("assign and unassign a system modifier tag", func(t *testing.T) {
		e, indoorTag, virtualTag, newAct, none := setup(t)
		ref := vtReference(t, vtDefaultHike())
		a, b := e.activity(vtAct{}), e.activity(vtAct{})
		e.apply(a, TotalsOptions{File: vtImpossibleDistance(ref)})
		recheckDrain(e)
		if _, err := e.db.AssignActivitiesToTag(e.ctx, indoorTag, e.user, []string{a, b}); err != nil {
			t.Fatalf("assign: %v", err)
		}
		recheckQueued(e, true, a, b)
		recheckDrain(e)
		if d := e.rows(a)[valuecheck.MetricDistance]; d.Decision != nil || d.Verdict != valuecheck.VerdictUnknown {
			t.Fatalf("indoor by tag: %s %s", vtDecision(d), d.Verdict)
		}
		if _, err := e.db.AssignActivitiesToTag(e.ctx, indoorTag, e.user, []string{a}); err != nil {
			t.Fatalf("assign again: %v", err)
		}
		none("an unchanged flag", a)
		if _, err := e.db.UnassignActivitiesFromTag(e.ctx, indoorTag, e.user, []string{a}); err != nil {
			t.Fatalf("unassign: %v", err)
		}
		recheckQueued(e, true, a)
		none("unassigning another activity", b)
		recheckDrain(e)
		if d := e.rows(a)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
			t.Fatalf("outdoor again: %s", vtDecision(d))
		}
		v := newAct()
		if _, err := e.db.AssignActivitiesToTag(e.ctx, virtualTag, e.user, []string{v}); err != nil {
			t.Fatalf("assign virtual: %v", err)
		}
		recheckQueued(e, true, v)
		recheckDrain(e)
	})

	t.Run("plain tag", func(t *testing.T) {
		e, _, _, newAct, none := setup(t)
		id := newAct()
		tag := vtPlainTag(e, "plain-"+id[:8])
		if _, err := e.db.AssignActivitiesToTag(e.ctx, tag, e.user, []string{id}); err != nil {
			t.Fatalf("assign: %v", err)
		}
		none("a plain tag", id)
	})

	// A plain custom tag (is_system=false, system_code=NULL) carrying a default
	// modifier name must stay decoupled from the activity modifier flag and must
	// not trigger value re-checks.
	t.Run("plain tag with a modifier name", func(t *testing.T) {
		e := newRecheckEnv(t)
		e.setSwitch(true)
		indoor := func(id string) bool {
			t.Helper()
			var v bool
			if err := e.pool.QueryRow(e.ctx, `SELECT COALESCE(is_indoor, false) FROM activities WHERE id = $1`, id).Scan(&v); err != nil {
				t.Fatalf("is_indoor: %v", err)
			}
			return v
		}
		a, b := e.activity(vtAct{}), e.activity(vtAct{})
		recheckDrain(e)
		tag := vtPlainTag(e, "Indoor")

		if _, err := e.db.AssignActivitiesToTag(e.ctx, tag, e.user, []string{a}); err != nil {
			t.Fatalf("assign: %v", err)
		}
		if indoor(a) {
			t.Fatal("plain custom tag named Indoor unexpectedly flipped is_indoor")
		}
		if r, ok := recheckLoad(e, a); ok {
			t.Fatalf("plain custom tag assign queued unexpected recheck: %+v", r)
		}
		if _, err := e.db.UnassignActivitiesFromTag(e.ctx, tag, e.user, []string{a}); err != nil {
			t.Fatalf("unassign: %v", err)
		}
		if indoor(a) {
			t.Fatal("unassign flipped is_indoor")
		}
		if r, ok := recheckLoad(e, a); ok {
			t.Fatalf("plain custom tag unassign queued unexpected recheck: %+v", r)
		}

		// The agent tool's single-activity variant.
		for _, mode := range []string{"add", "remove"} {
			tx, err := e.pool.Begin(e.ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			if _, _, err := e.db.AssignAgentTagTx(e.ctx, tx, tag, e.user, []string{b}, mode); err != nil {
				_ = tx.Rollback(e.ctx)
				t.Fatalf("agent %s: %v", mode, err)
			}
			if err := tx.Commit(e.ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			if indoor(b) {
				t.Fatalf("agent %s: plain custom tag flipped is_indoor = true", mode)
			}
			if r, ok := recheckLoad(e, b); ok {
				t.Fatalf("agent %s: plain custom tag queued unexpected recheck: %+v", mode, r)
			}
		}
	})

	t.Run("merge into a system modifier tag", func(t *testing.T) {
		e, indoorTag, _, newAct, none := setup(t)
		id, other := newAct(), newAct()
		tag := vtPlainTag(e, "hall-"+id[:8])
		if _, err := e.db.AssignActivitiesToTag(e.ctx, tag, e.user, []string{id}); err != nil {
			t.Fatalf("assign: %v", err)
		}
		if _, err := e.db.MergeTag(e.ctx, indoorTag, tag, e.user); err != nil {
			t.Fatalf("merge: %v", err)
		}
		recheckQueued(e, true, id)
		none("a merge into a tag the activity does not carry", other)
		recheckDrain(e)
	})

	t.Run("stale orphan cleanup leaves an assigned modifier intact", func(t *testing.T) {
		e, indoorTag, _, newAct, none := setup(t)
		id := newAct()
		if _, err := e.db.AssignActivitiesToTag(e.ctx, indoorTag, e.user, []string{id}); err != nil {
			t.Fatalf("assign: %v", err)
		}
		recheckDrain(e)
		if n, err := e.db.DeleteOrphanTag(e.ctx, e.user, "Indoor"); !errors.Is(err, ErrTagNameConflict) || n != 0 {
			t.Fatalf("orphan cleanup: %d %v", n, err)
		}
		none("refused orphan cleanup", id)
		var intact bool
		if err := e.pool.QueryRow(e.ctx, `SELECT is_indoor AND 'Indoor' = ANY(tags)
			AND EXISTS (SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2)
			FROM activities WHERE id = $1`, id, indoorTag).Scan(&intact); err != nil || !intact {
			t.Fatalf("modifier changed after stale cleanup: intact=%v err=%v", intact, err)
		}
	})

	t.Run("sport conflict resolution", func(t *testing.T) {
		e, _, _, newAct, none := setup(t)
		id := newAct()
		e.exec(`UPDATE activities SET sport_conflict_pending = true WHERE id = $1`, id)
		if ok, err := e.db.ResolveSportConflict(e.ctx, id, e.user, nil); err != nil || !ok {
			t.Fatalf("dismiss: %v %v", ok, err)
		}
		none("a dismissed conflict", id)
		e.exec(`UPDATE activities SET sport_conflict_pending = true WHERE id = $1`, id)
		indoor := true
		if ok, err := e.db.ResolveSportConflict(e.ctx, id, e.user, &SportConflictResolution{SportType: "running", IsIndoor: &indoor}); err != nil || !ok {
			t.Fatalf("resolve: %v %v", ok, err)
		}
		recheckQueued(e, false, id)
		recheckDrain(e)
	})
}

// A change of what a recording-group member offers the others as a sibling
// (its elevation file values, whether its altitude is elevation model
// altitude) re-checks the others: a member that switches to elevation model
// altitude no longer fixes their elevation, so their group evidence goes,
// and comes back with the recorded altitude.
func TestRecheck_GroupPeersAfterSiblingInputChange(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	devA := vcDevice(t, e.ctx, e.pool, e.user)
	devB := vcDevice(t, e.ctx, e.pool, e.user)
	own := e.activity(vtAct{deviceID: devA})
	sib := e.activity(vtAct{deviceID: devB})
	// The sibling's file agrees with its recording, the own file counts
	// far more. Both are stored before the group exists.
	sibFile := vtPlausible(ref)
	sibFile.ElevationGainM, sibFile.ElevationLossM = new(ref.Gain*1.05), new(ref.Loss*1.05)
	e.apply(sib, TotalsOptions{File: sibFile})
	ownFile := vtPlausible(ref)
	ownFile.ElevationGainM, ownFile.ElevationLossM = new(ref.Gain*2.5), new(ref.Loss*2.5)
	e.apply(own, TotalsOptions{File: ownFile})
	var groupID string
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, e.user).Scan(&groupID); err != nil {
		t.Fatalf("group: %v", err)
	}
	e.exec(`INSERT INTO recording_group_members (group_id, activity_id, is_fused)
	        SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, groupID, []string{own, sib})
	e.apply(own, TotalsOptions{})
	evidence := func(want bool) {
		t.Helper()
		el := e.rows(own)[valuecheck.MetricElevation]
		if got := el.ReasonCode == string(valuecheck.RuleElevGroupEvidence); got != want {
			t.Fatalf("own elevation %s %q, want group evidence %v", el.Verdict, el.ReasonCode, want)
		}
	}
	evidence(true)
	recheckDrain(e)

	// A re-evaluation that leaves the sibling inputs as they were queues
	// nothing for the others.
	e.apply(sib, TotalsOptions{})
	if r, ok := recheckLoad(e, own); ok {
		t.Fatalf("queue row of the own activity %+v after an unchanged sibling", r)
	}

	// The sibling's altitude becomes elevation model altitude.
	e.apply(sib, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceDEM},
		DEMStream: DEMStreamApplied})
	recheckQueued(e, false, own)
	if r, ok := recheckLoad(e, sib); ok && r.Recheck {
		t.Fatalf("the changed member queued a re-check of itself: %+v", r)
	}
	recheckDrain(e)
	evidence(false)

	// Back to the recorded altitude, from a batch run: the re-check of the
	// others is queued as a batch request.
	e.apply(sib, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceFile}, Bulk: true})
	recheckQueued(e, true, own)
	recheckDrain(e)
	evidence(true)

	// A new file elevation of the sibling that no longer agrees with its
	// recording: the evidence goes again.
	sibFile.ElevationGainM = new(ref.Gain * 3)
	e.apply(sib, TotalsOptions{File: sibFile})
	recheckQueued(e, false, own)
	recheckDrain(e)
	evidence(false)
}

func TestRuleChangesAccumulateOnlyPersistedMetadata(t *testing.T) {
	var changes RuleChanges
	var unchanged activityWriteInputs
	for _, field := range []string{"intensity", "hide_map", "is_round_trip"} {
		changes.record(field, unchanged, unchanged)
		if changes != (RuleChanges{}) {
			t.Fatalf("%s scheduled unrelated refreshes: %+v", field, changes)
		}
	}
	changes.record("set_name_template", unchanged, unchanged)
	if changes != (RuleChanges{FilePath: true}) {
		t.Fatalf("generated title: %+v", changes)
	}
	changes.record("visibility", unchanged, unchanged)
	changes.record("intensity", unchanged, unchanged)
	if changes != (RuleChanges{Sidecar: true, FilePath: true}) {
		t.Fatalf("accumulated changes: %+v", changes)
	}
}
