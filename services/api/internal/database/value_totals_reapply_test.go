package database

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

func TestReapplyActivityTotals_LiftReview(t *testing.T) {
	e := newVTEnv(t)
	e.setSwitch(true)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})

	// A lift over the whole climb removes the recorded ascent from the check.
	var liftID string
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, rejected_by_user)
		VALUES ($1, $2, $3, 3000, 300, false) RETURNING id`,
		id, vtStart, vtStart.Add(3000*time.Second)).Scan(&liftID); err != nil {
		t.Fatalf("insert lift: %v", err)
	}
	e.apply(id, TotalsOptions{File: vtFile(ref.GPS, ref.Gain/3, ref.Loss/3, ref.Moving)})
	before := e.rows(id)[valuecheck.MetricElevation]
	if vtDecision(before) == "auto/recording" && vtNear(e.cols(id).ElevationGainM, ref.Gain) {
		t.Fatalf("lift did not change the elevation check: %s", vtDecision(before))
	}

	e.exec(`UPDATE activity_lift_candidates SET rejected_by_user = true WHERE id = $1`, liftID)
	e.db.ReapplyActivityTotals(e.ctx, []string{id})
	after, cols := e.rows(id)[valuecheck.MetricElevation], e.cols(id)
	if vtDecision(after) != "auto/recording" || !vtNear(cols.ElevationGainM, ref.Gain) {
		t.Fatalf("after reject: %s gain %v want %v", vtDecision(after), cols.ElevationGainM, ref.Gain)
	}

	// Restoring the lift re-evaluates again.
	e.exec(`UPDATE activity_lift_candidates SET rejected_by_user = false WHERE id = $1`, liftID)
	e.db.ReapplyActivityTotals(e.ctx, []string{id})
	if got := e.rows(id)[valuecheck.MetricElevation]; vtDecision(got) == "auto/recording" {
		t.Fatalf("after restore the auto decision persists: %s", vtDecision(got))
	}
}

func TestReapplyActivityTotals_IndoorChange(t *testing.T) {
	e := newVTEnv(t)
	e.setSwitch(true)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
	if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
		t.Fatalf("setup: %s", vtDecision(d))
	}

	e.exec(`UPDATE activities SET is_indoor = true WHERE id = $1`, id)
	e.db.ReapplyActivityTotals(e.ctx, []string{id})
	d := e.rows(id)[valuecheck.MetricDistance]
	if d.Decision != nil || d.Verdict != valuecheck.VerdictUnknown {
		t.Fatalf("indoor: %s %s", vtDecision(d), d.Verdict)
	}
	if c := e.cols(id); !vtNear(c.DistanceM, ref.GPS*0.5) {
		t.Fatalf("distance column %v want file value", c.DistanceM)
	}
}

func TestReapplyActivityTotals_SiblingDelete(t *testing.T) {
	e := newVTEnv(t)
	h := vtDefaultHike()
	ref := vtReference(t, h)
	devA := vcDevice(t, e.ctx, e.pool, e.user)
	devB := vcDevice(t, e.ctx, e.pool, e.user)
	own := e.activity(vtAct{deviceID: devA})
	sh := h
	sh.SpeedMS = 1.4
	sib := e.activity(vtAct{deviceID: devB, hike: sh})
	sibRef := vtReference(t, sh)
	var groupID string
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, e.user).Scan(&groupID); err != nil {
		t.Fatalf("group: %v", err)
	}
	e.exec(`INSERT INTO recording_group_members (group_id, activity_id, is_fused)
	        SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, groupID, []string{own, sib})
	e.apply(own, TotalsOptions{File: vtPlausible(ref)})
	e.apply(own, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGroup, SourceActivityID: sib}})
	if !vtNear(e.cols(own).DistanceM, sibRef.GPS) {
		t.Fatalf("setup: group distance not applied")
	}

	deps, err := e.db.ValueDecisionDependents(e.ctx, e.user, []string{sib})
	if err != nil || len(deps) != 1 || deps[0] != own {
		t.Fatalf("dependents %v, %v", deps, err)
	}
	if deps, _ := e.db.ValueDecisionDependents(e.ctx, e.user, []string{sib, own}); len(deps) != 0 {
		t.Fatalf("dependents of both: %v", deps)
	}
	if err := e.db.DeleteActivity(e.ctx, e.user, sib); err != nil {
		t.Fatalf("delete sibling: %v", err)
	}
	if n := e.db.ReapplyActivityTotals(e.ctx, deps0(t, e, own)); n != 1 {
		t.Fatalf("changed = %d", n)
	}
	d := e.rows(own)[valuecheck.MetricDistance]
	if d.Decision == nil || d.ReasonCode != valueReasonSourceUnavailable || d.ReviewState != valueReviewOpen {
		t.Fatalf("fallback: %s %q %q", vtDecision(d), d.ReasonCode, d.ReviewState)
	}
	if !vtNear(e.cols(own).DistanceM, ref.GPS) {
		t.Fatalf("file distance not restored: %v", e.cols(own).DistanceM)
	}
}

func deps0(t *testing.T, _ *vtEnv, ids ...string) []string { t.Helper(); return ids }

func TestReapplyActivityTotals_GroupDissolveSchedulesReapply(t *testing.T) {
	e := newVTEnv(t)
	h := vtDefaultHike()
	ref := vtReference(t, h)
	own := e.activity(vtAct{deviceID: vcDevice(t, e.ctx, e.pool, e.user)})
	sh := h
	sh.SpeedMS = 1.4
	sib := e.activity(vtAct{deviceID: vcDevice(t, e.ctx, e.pool, e.user), hike: sh})
	var groupID string
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, e.user).Scan(&groupID); err != nil {
		t.Fatalf("group: %v", err)
	}
	e.exec(`INSERT INTO recording_group_members (group_id, activity_id, is_fused)
	        SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, groupID, []string{own, sib})
	e.apply(own, TotalsOptions{File: vtPlausible(ref)})
	e.apply(own, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGroup, SourceActivityID: sib}})

	if err := e.db.DissolveRecordingGroup(e.ctx, e.user, groupID); err != nil {
		t.Fatalf("dissolve: %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		d := e.rows(own)[valuecheck.MetricDistance]
		if d.ReasonCode == valueReasonSourceUnavailable {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no re-check after dissolve: %s %q", vtDecision(d), d.ReasonCode)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestMergeHWDevices_MovesValueRules(t *testing.T) {
	e := newVTEnv(t)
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
}

func TestMergeHWDevices_ReappliesAffectedActivities(t *testing.T) {
	e := newVTEnv(t)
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
	e.setRule(src, valuecheck.MetricDistance, valuecheck.PolicyStrict)

	if err := e.db.MergeHWDevices(e.ctx, e.user, src, dst); err != nil {
		t.Fatalf("merge: %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		d := e.rows(id)[valuecheck.MetricDistance]
		if vtDecision(d) == "device_rule/gps" && d.Decision.RuleDeviceID == dst {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no re-check after merge: %s", vtDecision(d))
		}
		time.Sleep(100 * time.Millisecond)
	}
	if d := e.rows(other)[valuecheck.MetricDistance]; d.Decision != nil {
		t.Fatalf("unrelated activity changed: %s", vtDecision(d))
	}
}

func (e *vtEnv) valueCheckJobs() []ValueCheckJobParams {
	e.t.Helper()
	rows, err := e.pool.Query(e.ctx, `
		SELECT run_params FROM background_jobs
		WHERE user_id = $1 AND job_type = $2 AND status = 'running'`, e.user, JobTypeValueCheck)
	if err != nil {
		e.t.Fatalf("query jobs: %v", err)
	}
	defer rows.Close()
	var out []ValueCheckJobParams
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			e.t.Fatal(err)
		}
		var p ValueCheckJobParams
		if err := json.Unmarshal(raw, &p); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func TestScheduleActivityTotalsRecheck_SmallSetRunsDetached(t *testing.T) {
	e := newVTEnv(t)
	e.setSwitch(false)
	ref := vtReference(t, vtDefaultHike())
	dev := vcDevice(t, e.ctx, e.pool, e.user)
	id := e.activity(vtAct{deviceID: dev})
	e.apply(id, TotalsOptions{File: vtNotableDistance(ref)})
	e.setRule(dev, valuecheck.MetricDistance, valuecheck.PolicyStrict)

	e.db.ScheduleActivityTotalsRecheck(e.ctx, e.user, []string{id})
	if jobs := e.valueCheckJobs(); len(jobs) != 0 {
		t.Fatalf("small set enqueued a job: %+v", jobs)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		d := e.rows(id)[valuecheck.MetricDistance]
		if vtDecision(d) == "device_rule/gps" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no detached re-check: %s", vtDecision(d))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestScheduleActivityTotalsRecheck_LargeSetUsesBatchJob(t *testing.T) {
	e := newVTEnv(t)
	ids := make([]string, valueRecheckInlineMax+1)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	e.db.ScheduleActivityTotalsRecheck(e.ctx, e.user, ids)
	jobs := e.valueCheckJobs()
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d, want 1", len(jobs))
	}
	if jobs[0].UserID != e.user || jobs[0].DryRun || len(jobs[0].ActivityIDs) != len(ids) {
		t.Fatalf("job params = user %q dry %v ids %d", jobs[0].UserID, jobs[0].DryRun, len(jobs[0].ActivityIDs))
	}
	// The server scheduled it: neither a device rule apply nor a re-check
	// the user started, even though it lists activities.
	if jobs[0].Origin != ValueCheckOriginSystem || jobs[0].DeviceID != "" {
		t.Fatalf("job origin %q device %q, want %q without a device", jobs[0].Origin, jobs[0].DeviceID, ValueCheckOriginSystem)
	}
}

func TestScheduleActivityTotalsRecheck_RunningJobFallsBackToDetached(t *testing.T) {
	e := newVTEnv(t)
	e.setSwitch(false)
	ref := vtReference(t, vtDefaultHike())
	dev := vcDevice(t, e.ctx, e.pool, e.user)
	id := e.activity(vtAct{deviceID: dev})
	e.apply(id, TotalsOptions{File: vtNotableDistance(ref)})
	e.setRule(dev, valuecheck.MetricDistance, valuecheck.PolicyStrict)

	existing, started, err := e.db.InsertLeaseJob(e.ctx, e.user, JobTypeValueCheck, []byte(`{}`))
	if err != nil || !started {
		t.Fatalf("setup job: %v started=%v", err, started)
	}
	// Bound of zero sends the single activity down the batch-job branch.
	e.db.scheduleActivityTotalsRecheck(e.ctx, e.user, []string{id}, 0)
	jobs := e.valueCheckJobs()
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d, want only the existing one (%s)", len(jobs), existing)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		d := e.rows(id)[valuecheck.MetricDistance]
		if vtDecision(d) == "device_rule/gps" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no fallback re-check: %s", vtDecision(d))
		}
		time.Sleep(100 * time.Millisecond)
	}
}
