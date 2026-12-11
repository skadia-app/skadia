package database

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Selection, cancellation and phase of the value_check job. Synthetic
// activities of the vtEnv fixture (jobs_lease_test.go).

// recordValueCheckSteps records the activities the job processes until the
// test ends; after, when set, runs after each of them.
func recordValueCheckSteps(t *testing.T, after func(activityID string, n int)) func() []string {
	t.Helper()
	var ids []string
	valueCheckJobAfterStepHook = func(id string) {
		ids = append(ids, id)
		if after != nil {
			after(id, len(ids))
		}
	}
	t.Cleanup(func() { valueCheckJobAfterStepHook = nil })
	return func() []string {
		out := slices.Clone(ids)
		ids = nil
		return out
	}
}

// vcSelectionActivity inserts a bare activity with the given sport, format
// ("" = none) and start.
func (e *vtEnv) vcSelectionActivity(sport, format string, start time.Time) string {
	e.t.Helper()
	id := e.activity(vtAct{noStream: true})
	e.exec(`UPDATE activities SET sport_type = $2, original_file_format = NULLIF($3, ''),
	        started_at = $4::timestamptz, ended_at = $4::timestamptz + INTERVAL '1 hour' WHERE id = $1`,
		id, sport, format, start)
	return id
}

func TestValueCheckJobParams_Normalize(t *testing.T) {
	const user = "00000000-0000-0000-0000-0000000000a1"
	const act = "00000000-0000-0000-0000-0000000000b1"
	cases := []struct {
		name    string
		p       ValueCheckJobParams
		origin  string
		wantErr string
	}{
		{"legacy all", ValueCheckJobParams{}, ValueCheckOriginWorkshop, ""},
		{"legacy ids", ValueCheckJobParams{ActivityIDs: []string{act}}, ValueCheckOriginDeviceRule, ""},
		{"workshop filter", ValueCheckJobParams{Origin: ValueCheckOriginWorkshop, Filter: &ValueCheckFilter{Format: "gpx"}}, ValueCheckOriginWorkshop, ""},
		{"device rule", ValueCheckJobParams{Origin: ValueCheckOriginDeviceRule, DeviceID: act, ActivityIDs: []string{act}}, ValueCheckOriginDeviceRule, ""},
		// Server-side re-checks go through the queue, never a value_check job.
		{"system origin", ValueCheckJobParams{Origin: "system", ActivityIDs: []string{act}}, "", "invalid params"},
		{"ids and filter", ValueCheckJobParams{ActivityIDs: []string{act}, Filter: &ValueCheckFilter{}}, "", "invalid params"},
		{"unknown origin", ValueCheckJobParams{Origin: "import"}, "", "invalid params"},
		{"malformed id", ValueCheckJobParams{ActivityIDs: []string{"x"}}, "", "invalid activity id"},
		{"other user", ValueCheckJobParams{UserID: act}, "", "params user does not match the job user"},
	}
	for _, c := range cases {
		err := c.p.normalize(user)
		if c.wantErr != "" {
			if err == nil || err.Error() != c.wantErr {
				t.Errorf("%s: %v, want %q", c.name, err, c.wantErr)
			}
			continue
		}
		if err != nil || c.p.Origin != c.origin {
			t.Errorf("%s: origin %q err %v, want %q", c.name, c.p.Origin, err, c.origin)
		}
	}
}

// ParseValueCheckJobParams reads stored run_params as the job does.
func TestParseValueCheckJobParams(t *testing.T) {
	const user = "00000000-0000-0000-0000-0000000000a1"
	const act = "00000000-0000-0000-0000-0000000000b1"
	p, err := ParseValueCheckJobParams(user, []byte(`{"user_id":"`+user+`","activity_ids":["`+act+`"],"dry_run":true}`))
	if err != nil || p.Origin != ValueCheckOriginDeviceRule || !p.DryRun || len(p.ActivityIDs) != 1 {
		t.Fatalf("legacy ids: %+v, %v", p, err)
	}
	p, err = ParseValueCheckJobParams(user, []byte(`{"origin":"workshop","filter":{"format":"fit"}}`))
	if err != nil || p.Origin != ValueCheckOriginWorkshop || p.Filter == nil || p.Filter.Format != "fit" {
		t.Fatalf("workshop filter: %+v, %v", p, err)
	}
	for _, raw := range []string{`not json`, `{"origin":"import"}`, `{"user_id":"` + act + `"}`} {
		if _, err := ParseValueCheckJobParams(user, []byte(raw)); !errors.Is(err, ErrInvalidValueCheckParams) {
			t.Errorf("%s: %v, want ErrInvalidValueCheckParams", raw, err)
		}
	}
}

// The filter selects exactly what ListActivityIDsFiltered selects, in the
// job, in its count and in CountValueCheckSelection; another user's
// activities never appear.
func TestValueCheckJob_SelectionParity(t *testing.T) {
	e := newVTEnv(t)
	o := &vtEnv{t: t, ctx: e.ctx, pool: e.pool, db: e.db, user: vcUser(t, e.ctx, e.pool)}
	after := time.Date(2031, 4, 1, 0, 0, 0, 0, time.UTC)
	before := time.Date(2031, 5, 1, 0, 0, 0, 0, time.UTC)
	// Starts on both sides of the bounds and on each bound (after is
	// inclusive, before exclusive).
	starts := []time.Time{after.Add(-time.Hour), after, after.Add(240 * time.Hour), before, before.Add(time.Hour)}
	for i, st := range starts {
		for _, sport := range []string{"hiking", "cycling"} {
			format := "fit"
			if i%2 == 1 {
				format = "gpx"
			}
			e.vcSelectionActivity(sport, format, st)
			o.vcSelectionActivity(sport, format, st)
		}
	}
	e.vcSelectionActivity("cycling", "", after.Add(time.Hour)) // no format
	foreign := map[string]bool{}
	for _, id := range o.bareActivities(0) {
		foreign[id] = true
	}
	steps := recordValueCheckSteps(t, nil)

	cases := []struct {
		name   string
		filter *ValueCheckFilter
	}{
		{"all", nil},
		{"sport", &ValueCheckFilter{SportTypes: []string{"cycling"}}},
		{"format", &ValueCheckFilter{Format: "gpx"}},
		{"dates", &ValueCheckFilter{After: &after, Before: &before}},
		{"combined", &ValueCheckFilter{SportTypes: []string{"hiking"}, Format: "fit", After: &after}},
		{"empty fields", &ValueCheckFilter{SportTypes: []string{}}},
	}
	for i, c := range cases {
		var rf *ReprocessFilter
		if c.filter != nil {
			rf = &ReprocessFilter{SportTypes: c.filter.SportTypes, Format: c.filter.Format, Before: c.filter.Before, After: c.filter.After}
		}
		want, err := e.db.ListActivityIDsFiltered(e.ctx, e.user, rf)
		if err != nil {
			t.Fatalf("%s: ListActivityIDsFiltered: %v", c.name, err)
		}
		slices.Sort(want)
		p := ValueCheckJobParams{Origin: ValueCheckOriginWorkshop, Filter: c.filter, DryRun: true}
		n, err := e.db.CountValueCheckSelection(e.ctx, e.user, p)
		if err != nil || n != int64(len(want)) {
			t.Fatalf("%s: CountValueCheckSelection %d %v, want %d", c.name, n, err, len(want))
		}
		id := e.runValueCheck(p, "w-"+c.name)
		got := steps()
		if !slices.Equal(got, want) {
			t.Fatalf("%s: processed %v, want %v", c.name, got, want)
		}
		for _, g := range got {
			if foreign[g] {
				t.Fatalf("%s: processed another user's activity", c.name)
			}
		}
		if r := e.jobRow(id); r.Status != "completed" || r.Total != int64(len(want)) {
			t.Fatalf("%s: job %+v", c.name, r)
		}
		if i > 0 && len(want) == 0 {
			t.Fatalf("%s: empty selection proves nothing", c.name)
		}
		e.exec(`DELETE FROM background_jobs WHERE id = $1`, id)
	}

	// ids and filter together, or an unknown origin: invalid.
	ids := e.bareActivities(0)[:2]
	for name, p := range map[string]ValueCheckJobParams{
		"ids and filter": {ActivityIDs: ids, Filter: &ValueCheckFilter{Format: "fit"}},
		"unknown origin": {Origin: "elsewhere"},
	} {
		if _, err := e.db.CountValueCheckSelection(e.ctx, e.user, p); !errors.Is(err, ErrInvalidValueCheckParams) {
			t.Fatalf("%s: count %v, want ErrInvalidValueCheckParams", name, err)
		}
		id := e.runValueCheck(p, "w-invalid")
		if _, _, errText := e.leaseState(id); e.jobRow(id).Status != "failed" || errText != "invalid params" {
			t.Fatalf("%s: job %+v %q", name, e.jobRow(id), errText)
		}
		if len(steps()) != 0 {
			t.Fatalf("%s: invalid job processed activities", name)
		}
		e.exec(`DELETE FROM background_jobs WHERE id = $1`, id)
	}
	// Another user's params.
	if _, err := e.db.CountValueCheckSelection(e.ctx, e.user, ValueCheckJobParams{UserID: o.user}); !errors.Is(err, ErrInvalidValueCheckParams) {
		t.Fatalf("other user's params: %v", err)
	}

	// A job stored before origins existed still runs, with ids only those.
	legacy, _ := json.Marshal(map[string]any{"user_id": e.user, "activity_ids": ids, "dry_run": true})
	id, ok, err := e.db.InsertLeaseJob(e.ctx, e.user, JobTypeValueCheck, legacy)
	if err != nil || !ok {
		t.Fatalf("insert legacy job: %v %v", ok, err)
	}
	t.Cleanup(func() { _, _ = e.pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, id) })
	j := e.claim("w-legacy", time.Minute)
	if err := e.db.RunValueCheckJob(e.ctx, j, "w-legacy", time.Minute); err != nil {
		t.Fatalf("legacy run: %v", err)
	}
	if got := steps(); !slices.Equal(got, ids) || e.jobRow(id).Status != "completed" {
		t.Fatalf("legacy job processed %v (%+v), want %v", got, e.jobRow(id), ids)
	}
}

type vcJobState struct {
	Status, Error, LockedBy, RunParams string
	Finished                           bool
}

func (e *vtEnv) vcJobState(id string) vcJobState {
	e.t.Helper()
	var s vcJobState
	var errT, locked *string
	if err := e.pool.QueryRow(e.ctx, `
		SELECT status, error, locked_by, run_params::text, finished_at IS NOT NULL
		FROM background_jobs WHERE id = $1`, id).Scan(&s.Status, &errT, &locked, &s.RunParams, &s.Finished); err != nil {
		e.t.Fatalf("job state: %v", err)
	}
	s.Error, s.LockedBy = strOrEmpty(errT), strOrEmpty(locked)
	return s
}

func (e *vtEnv) notificationCount() int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM notifications WHERE user_id = $1`, e.user).Scan(&n); err != nil {
		e.t.Fatalf("count notifications: %v", err)
	}
	return n
}

func (e *vtEnv) activeJob(id string) (BackgroundJob, bool) {
	e.t.Helper()
	jobs, err := e.db.ListActiveBackgroundJobs(e.ctx, e.user, false, nil)
	if err != nil {
		e.t.Fatalf("ListActiveBackgroundJobs: %v", err)
	}
	for _, j := range jobs {
		if j.ID == id {
			return j, true
		}
	}
	return BackgroundJob{}, false
}

// A cancel request during a real run stops the worker before its next
// activity; the job ends as cancelled with the counts of the activities it
// processed and without a notification.
func TestValueCheckJob_CancelWhileRunning(t *testing.T) {
	e := newVTEnv(t)
	ids := e.bareActivities(5)
	id := e.valueCheckJob(ValueCheckJobParams{Origin: ValueCheckOriginWorkshop})
	var answer string
	steps := recordValueCheckSteps(t, func(_ string, n int) {
		if n == 2 {
			var err error
			if answer, err = e.db.RequestLeaseJobCancel(e.ctx, e.user, JobTypeValueCheck, id); err != nil {
				t.Errorf("cancel: %v", err)
			}
		}
	})
	j := e.claim("w-a", time.Minute)
	if err := e.db.RunValueCheckJob(e.ctx, j, "w-a", time.Minute); err != nil {
		t.Fatalf("run: %v", err)
	}
	if answer != LeaseJobCancelling {
		t.Fatalf("cancel answer %q, want %q", answer, LeaseJobCancelling)
	}
	if got := steps(); !slices.Equal(got, ids[:2]) {
		t.Fatalf("processed %v, want the first two", got)
	}
	s, r, c := e.vcJobState(id), e.jobRow(id), e.jobCounts(id)
	if s.Status != "cancelled" || s.Error != "cancelled" || !s.Finished || s.LockedBy != "w-a" {
		t.Fatalf("job state %+v", s)
	}
	if c.Processed != 2 || r.Progress != 2 || r.Cursor != ids[1] || r.Total != 5 {
		t.Fatalf("job %+v counts %+v", r, c)
	}
	// The two processed activities keep their result.
	if got := e.checkedActivities(); len(got) != 2 || !got[ids[0]] || !got[ids[1]] {
		t.Fatalf("checked %v", got)
	}
	if n := e.notificationCount(); n != 0 {
		t.Fatalf("%d notifications for a cancelled job", n)
	}
	if aj, ok := e.activeJob(id); !ok || aj.Status != "cancelled" {
		t.Fatalf("cancelled job not listed as active: %+v %v", aj, ok)
	}
	e.exec(`UPDATE background_jobs SET finished_at = NOW() - INTERVAL '6 minutes' WHERE id = $1`, id)
	if _, ok := e.activeJob(id); ok {
		t.Fatal("cancelled job listed after 5 minutes")
	}
	// Ended: a further request finds no running job.
	if a, err := e.db.RequestLeaseJobCancel(e.ctx, e.user, JobTypeValueCheck, id); err != nil || a != "" {
		t.Fatalf("cancel after the end: %q %v", a, err)
	}
}

// Without a live lease the job is cancelled at once and never claimed;
// requests for another user, another type, a malformed id or a finished
// job change nothing.
func TestValueCheckJob_CancelWithoutLease(t *testing.T) {
	e := newVTEnv(t)
	e.bareActivities(2)
	other := vcUser(t, e.ctx, e.pool)

	id := e.valueCheckJob(ValueCheckJobParams{Origin: ValueCheckOriginWorkshop})
	unchanged := e.vcJobState(id)
	for name, req := range map[string][3]string{
		"other user": {other, JobTypeValueCheck, id},
		"other type": {e.user, JobTypeValueBulk, id},
		"malformed":  {e.user, JobTypeValueCheck, "not-a-job"},
		"bad user":   {"x", JobTypeValueCheck, id},
	} {
		if a, err := e.db.RequestLeaseJobCancel(e.ctx, req[0], req[1], req[2]); err != nil || a != "" {
			t.Fatalf("%s: %q %v", name, a, err)
		}
		if s := e.vcJobState(id); s != unchanged {
			t.Fatalf("%s: job changed %+v", name, s)
		}
	}
	if a, err := e.db.RequestLeaseJobCancel(e.ctx, e.user, JobTypeValueCheck, id); err != nil || a != LeaseJobCancelled {
		t.Fatalf("cancel: %q %v", a, err)
	}
	s := e.vcJobState(id)
	if s.Status != "cancelled" || s.Error != "cancelled" || !s.Finished || s.LockedBy != "" || s.RunParams != unchanged.RunParams {
		t.Fatalf("job state %+v", s)
	}
	if j := e.claim("w-a", time.Minute); j != nil {
		t.Fatalf("cancelled job claimed: %+v", j)
	}
	if aj, ok := e.activeJob(id); !ok || aj.Status != "cancelled" {
		t.Fatalf("cancelled job not listed: %+v %v", aj, ok)
	}
	e.exec(`DELETE FROM background_jobs WHERE id = $1`, id)

	// A completed job is not running any more.
	id = e.runValueCheck(ValueCheckJobParams{}, "w-b")
	done := e.vcJobState(id)
	if a, err := e.db.RequestLeaseJobCancel(e.ctx, e.user, JobTypeValueCheck, id); err != nil || a != "" {
		t.Fatalf("completed: %q %v", a, err)
	}
	if s := e.vcJobState(id); s != done {
		t.Fatalf("completed job changed %+v", s)
	}
	e.exec(`DELETE FROM background_jobs WHERE id = $1`, id)

	// An expired lease counts as none: the job is cancelled at once and
	// its stalled worker stops on its next write.
	id = e.valueCheckJob(ValueCheckJobParams{})
	j := e.claim("w-c", time.Minute)
	e.expireLease(id)
	if a, err := e.db.RequestLeaseJobCancel(e.ctx, e.user, JobTypeValueCheck, id); err != nil || a != LeaseJobCancelled {
		t.Fatalf("expired lease: %q %v", a, err)
	}
	if err := e.db.RunValueCheckJob(e.ctx, j, "w-c", time.Minute); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stalled worker: %v, want ErrLeaseLost", err)
	}
	if s := e.vcJobState(id); s.Status != "cancelled" {
		t.Fatalf("stalled worker changed the job: %+v", s)
	}
}

// A dry run inserted with its phase carries it from the insert on.
func TestInsertLeaseJobWithPhase(t *testing.T) {
	e := newVTEnv(t)
	params, _ := json.Marshal(ValueCheckJobParams{UserID: e.user, Origin: ValueCheckOriginWorkshop, DryRun: true})
	id, ok, err := e.db.InsertLeaseJobWithPhase(e.ctx, e.user, JobTypeValueCheck, JobPhaseValueCheckPreview, params)
	if err != nil || !ok {
		t.Fatalf("insert: %v %v", ok, err)
	}
	t.Cleanup(func() { _, _ = e.pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, id) })
	var phase *string
	if err := e.pool.QueryRow(e.ctx, `SELECT phase FROM background_jobs WHERE id = $1`, id).Scan(&phase); err != nil {
		t.Fatalf("load: %v", err)
	}
	if phase == nil || *phase != JobPhaseValueCheckPreview {
		t.Fatalf("phase %v", phase)
	}
	// The running slot is shared: a second insert is refused.
	if _, ok, err := e.db.InsertLeaseJobWithPhase(e.ctx, e.user, JobTypeValueCheck, JobPhaseValueCheckPreview, params); err != nil || ok {
		t.Fatalf("second insert: %v %v", ok, err)
	}
	e.exec(`DELETE FROM background_jobs WHERE id = $1`, id)
	id = e.valueCheckJob(ValueCheckJobParams{})
	if err := e.pool.QueryRow(e.ctx, `SELECT phase FROM background_jobs WHERE id = $1`, id).Scan(&phase); err != nil || phase != nil {
		t.Fatalf("InsertLeaseJob phase %v %v, want NULL", phase, err)
	}
}

// Dry and real runs leave a pending value transition and a pending split
// as they are.
func TestValueCheckJob_PendingTransitionsUntouched(t *testing.T) {
	e := newVTEnv(t)
	vqCleanupJobs(e)
	e.setSwitch(true)
	ref := vtReference(t, vtDefaultHike())
	split := e.activity(vtAct{})
	e.apply(split, TotalsOptions{File: vtImpossibleDistance(ref), SkipCheck: true})
	sp, err := vqSplit(e, split, vtStart.Add(30*time.Minute))
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	splitRow, _ := vqLoad(e, split, valuecheck.MetricElevation)
	queued := e.activity(vtAct{})
	e.apply(queued, TotalsOptions{File: vtImpossibleDistance(ref), SkipCheck: true})
	vqEnqueue(e, queued, valuecheck.MetricDistance, valuecheck.SourceFile)
	transitions := func() string {
		t.Helper()
		var s string
		if err := e.pool.QueryRow(e.ctx, `
			SELECT COALESCE(md5(string_agg(t::text, '|' ORDER BY t.activity_id, t.metric)), '')
			FROM activity_value_transitions t WHERE t.user_id = $1`, e.user).Scan(&s); err != nil {
			t.Fatalf("transitions: %v", err)
		}
		return s
	}
	want := transitions()

	dry := e.runValueCheck(ValueCheckJobParams{DryRun: true}, "w-a")
	if got := transitions(); got != want {
		t.Fatal("dry run changed a transition row")
	}
	if c := e.jobCounts(dry); c.Errors != 0 || c.Processed != 2 {
		t.Fatalf("dry run counts %+v", c)
	}
	e.exec(`DELETE FROM background_jobs WHERE id = $1`, dry)
	realRun := e.runValueCheck(ValueCheckJobParams{}, "w-b")
	if got := transitions(); got != want {
		t.Fatal("real run changed a transition row")
	}
	if c := e.jobCounts(realRun); c.Errors != 0 || c.Processed != 2 {
		t.Fatalf("real run counts %+v", c)
	}
	vqSplitUnchanged(e, split, sp, splitRow.requestedAt)
}
