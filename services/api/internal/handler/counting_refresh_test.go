package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func claimCountingRefresh(t *testing.T, db *database.DB, userID string) *database.LeaseJob {
	t.Helper()
	job, err := db.ClaimUserLeaseJob(t.Context(), "test-worker", userID, []string{database.JobTypeCountingRefresh}, time.Minute)
	if err != nil {
		t.Fatalf("claim counting refresh: %v", err)
	}
	return job
}

// drainCountingRefresh runs the user's counting_refresh jobs until none is
// left to claim, and returns how many it ran.
func drainCountingRefresh(t *testing.T, h *Handler, userID string) int {
	t.Helper()
	for runs := range 10 {
		job := claimCountingRefresh(t, h.DB, userID)
		if job == nil {
			return runs
		}
		if err := h.runCountingRefreshJob(t.Context(), job, "test-worker", time.Minute); err != nil {
			t.Fatalf("counting refresh: %v", err)
		}
	}
	t.Fatal("counting refresh does not end")
	return 0
}

type countingEnv struct {
	*testing.T
	h                   *Handler
	db                  *database.DB
	user, gear, segment string
}

func newCountingEnv(t *testing.T) *countingEnv {
	t.Helper()
	db := &database.DB{Pool: testdb.Open(t)}
	e := &countingEnv{T: t, db: db, h: &Handler{
		DB: db, PMC: &pmc.Service{DB: db, LockWait: 200 * time.Millisecond}, AnalyticsInvalidator: &event.FakeInvalidator{},
	}}
	t.Cleanup(shutdown.Reset)
	e.user = insertTestUser(t, db.Pool)
	e.gear = insertGroupRefreshGear(t, db.Pool, e.user)
	e.segment = insertTestSegment(t, db.Pool, e.user, TestSegmentOpts{})
	return e
}

func (e *countingEnv) exec(sql string, args ...any) {
	e.Helper()
	if _, err := e.db.Pool.Exec(e.Context(), sql, args...); err != nil {
		e.Fatalf("%s: %v", sql, err)
	}
}

func (e *countingEnv) count(sql string, args ...any) int {
	e.Helper()
	var n int
	if err := e.db.Pool.QueryRow(e.Context(), sql, args...).Scan(&n); err != nil {
		e.Fatalf("%s: %v", sql, err)
	}
	return n
}

// activity adds a ride with a track, gear, a training load and a segment
// effort, all with their stored results.
func (e *countingEnv) activity(daysAgo int, load, seconds float64) string {
	e.Helper()
	id := insertGroupRefreshGPSActivity(e.T, e.db, e.user, e.gear, 1000)
	at := time.Now().UTC().Truncate(time.Second).AddDate(0, 0, -daysAgo)
	e.exec(`UPDATE activities SET computed_tss = $2, visibility = 'public', started_at = $3::timestamptz, ended_at = $3::timestamptz + interval '30 minutes' WHERE id = $1`, id, load, at)
	effort := insertTestEffortForActivity(e.T, e.db.Pool, e.segment, lookupLatestTestSegmentVersion(e.T, e.db.Pool, e.segment), id, e.user, false)
	e.exec(`UPDATE segment_efforts SET elapsed_time_s = $2 WHERE id = $1`, effort, seconds)
	return id
}

// settle brings every stored result up to date and forgets the fixture's own
// changes.
func (e *countingEnv) settle() {
	e.Helper()
	e.db.StartCountingRefresh(e.Context(), e.user)
	drainCountingRefresh(e.T, e.h, e.user)
	if n := e.pending(); n != 0 {
		e.Fatalf("%d changes left after the fixture", n)
	}
	e.exec(`INSERT INTO analytics_cache (user_id, cache_key, data) VALUES ($1, 'counting-test', '{}')
		ON CONFLICT DO NOTHING`, e.user)
}

func (e *countingEnv) pending() int {
	e.Helper()
	return e.count(`SELECT count(*) FROM counting_changes WHERE user_id = $1`, e.user)
}

func (e *countingEnv) runningJobs() int {
	e.Helper()
	return e.count(`SELECT count(*) FROM background_jobs WHERE user_id = $1 AND job_type = 'counting_refresh' AND status = 'running'`, e.user)
}

func (e *countingEnv) heat(id string) bool { return groupRefreshHeatmapLines(e.T, e.db.Pool, id) > 0 }

func (e *countingEnv) load() float64 { return storedTrainingLoad(e.T, e.db.Pool, e.user) }

func (e *countingEnv) cached() bool {
	return e.count(`SELECT count(*) FROM analytics_cache WHERE user_id = $1`, e.user) > 0
}

// ranks returns the public rank per activity.
func (e *countingEnv) ranks() map[string]int {
	e.Helper()
	rows, err := e.db.Pool.Query(e.Context(), `SELECT activity_id::text, COALESCE(rank_overall, 0) FROM segment_efforts WHERE segment_id = $1`, e.segment)
	if err != nil {
		e.Fatal(err)
	}
	got := map[string]int{}
	var id string
	var rank int
	if _, err := pgx.ForEachRow(rows, []any{&id, &rank}, func() error { got[id] = rank; return nil }); err != nil {
		e.Fatal(err)
	}
	return got
}

func (e *countingEnv) wantRanks(want map[string]int) {
	e.Helper()
	if got := e.ranks(); !maps.Equal(got, want) {
		e.Fatalf("ranks = %v, want %v", got, want)
	}
}

// Both exclusions reach every stored result, and switching them back restores
// it. The job survives a process that stops between the change and its start.
func TestCountingRefresh_Exclusions(t *testing.T) {
	e := newCountingEnv(t)
	kept, toggled := e.activity(2, 40, 100), e.activity(1, 60, 90)
	e.settle()
	if e.load() != 100 || !e.heat(toggled) || !e.cached() {
		t.Fatalf("fixture: load %v, heat %v, cached %v", e.load(), e.heat(toggled), e.cached())
	}

	set := func(column string, value bool) {
		t.Helper()
		update := &model.ActivityUpdate{ExcludeFromStats: &value}
		if column == "exclude_from_heatmap" {
			update = &model.ActivityUpdate{ExcludeFromHeatmap: &value}
		}
		if _, err := e.db.UpdateActivity(t.Context(), toggled, e.user, update); err != nil {
			t.Fatal(err)
		}
		if e.pending() != 1 || e.runningJobs() != 1 {
			t.Fatalf("%s: %d changes, %d jobs; want one each", column, e.pending(), e.runningJobs())
		}
		if n := drainCountingRefresh(t, e.h, e.user); n != 1 || e.pending() != 0 {
			t.Fatalf("%s: %d runs, %d changes left", column, n, e.pending())
		}
	}
	set("exclude_from_stats", true)
	if e.load() != 40 || !e.heat(toggled) || e.cached() {
		t.Fatalf("excluded from statistics: load %v, heat %v, cached %v", e.load(), e.heat(toggled), e.cached())
	}
	set("exclude_from_stats", false)
	if e.load() != 100 {
		t.Fatalf("counted again: load %v", e.load())
	}
	set("exclude_from_heatmap", true)
	if e.heat(toggled) || !e.heat(kept) || e.load() != 100 {
		t.Fatalf("excluded from the heatmap: heat %v, other %v, load %v", e.heat(toggled), e.heat(kept), e.load())
	}

	// A writer outside the application, and no process that starts the job.
	e.exec(`UPDATE activities SET exclude_from_heatmap = false, exclude_from_stats = true WHERE id = $1`, toggled)
	if e.runningJobs() != 0 || e.pending() != 1 {
		t.Fatalf("%d jobs, %d changes; want the change only", e.runningJobs(), e.pending())
	}
	if _, err := e.db.EnsureCountingRefreshJobs(t.Context()); err != nil {
		t.Fatal(err)
	}
	drainCountingRefresh(t, e.h, e.user)
	if !e.heat(toggled) || e.load() != 40 {
		t.Fatalf("after the sweep: heat %v, load %v", e.heat(toggled), e.load())
	}
	if n := e.count(`SELECT count(*) FROM notifications WHERE user_id = $1`, e.user); n != 0 {
		t.Fatalf("%d notifications, want none", n)
	}
}

// The efforts of a deleted activity are gone when the job runs; the others
// must still move up, and the curve must lose its first and last days.
func TestCountingRefresh_Delete(t *testing.T) {
	e := newCountingEnv(t)
	oldest, record, latest := e.activity(30, 10, 120), e.activity(10, 20, 80), e.activity(1, 40, 100)
	e.settle()
	e.wantRanks(map[string]int{record: 1, latest: 2, oldest: 3})

	remove := func(ids ...string) {
		t.Helper()
		if n, err := e.db.DeleteActivities(t.Context(), e.user, ids); err != nil || int(n) != len(ids) {
			t.Fatalf("delete: %d, %v", n, err)
		}
		drainCountingRefresh(t, e.h, e.user)
	}
	remove(record)
	e.wantRanks(map[string]int{latest: 1, oldest: 2})
	if e.load() != 50 {
		t.Fatalf("load %v, want 50", e.load())
	}
	remove(oldest, latest)
	if n := e.count(`SELECT count(*) FROM pmc_daily WHERE user_id = $1`, e.user); n != 0 {
		t.Fatalf("%d days of the curve without activities", n)
	}
}

// Another primary recording: the curve and the ranks follow it, and the
// recording that no longer counts keeps its heatmap rows.
func TestCountingRefresh_GroupPrimary(t *testing.T) {
	e := newCountingEnv(t)
	first, second := e.activity(1, 40, 100), e.activity(1, 60, 100)
	group, err := e.db.GroupRecordings(t.Context(), e.user, []string{first, second})
	if err != nil {
		t.Fatal(err)
	}
	for _, primary := range []string{first, second, first} {
		other, load := second, 40.0
		if primary == second {
			other, load = first, 60
		}
		if err := e.db.SetRecordingGroupPrimary(t.Context(), e.user, group.ID, primary); err != nil {
			t.Fatal(err)
		}
		drainCountingRefresh(t, e.h, e.user)
		if e.load() != load || !e.heat(primary) || !e.heat(other) || e.pending() != 0 {
			t.Fatalf("load %v, want %v; heat %v/%v; %d changes left", e.load(), load, e.heat(primary), e.heat(other), e.pending())
		}
		if n := groupRefreshGearActivities(t, e.db.Pool, e.gear); n != 1 {
			t.Fatalf("gear counts %d activities, want 1", n)
		}
	}
}

// A busy training load curve is no failure of the changes: they stay until the
// curve could be recalculated.
func TestCountingRefresh_BusyCurveKeepsChanges(t *testing.T) {
	e := newCountingEnv(t)
	id := e.activity(1, 60, 100)
	e.settle()
	unlock, err := e.h.PMC.LockRecalc(t.Context(), e.user)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.UpdateActivity(t.Context(), id, e.user, &model.ActivityUpdate{ExcludeFromStats: new(true)}); err != nil {
		t.Fatal(err)
	}
	for run := range countingRefreshAttempts + 1 {
		if n := drainCountingRefresh(t, e.h, e.user); n != 1 {
			t.Fatalf("run %d: %d runs, want one and then a pause", run, n)
		}
		if e.pending() != 1 || e.runningJobs() != 1 {
			t.Fatalf("run %d: %d changes, %d jobs", run, e.pending(), e.runningJobs())
		}
		e.exec(`UPDATE background_jobs SET lease_until = NOW() - interval '1 second' WHERE user_id = $1`, e.user)
	}
	unlock()
	drainCountingRefresh(t, e.h, e.user)
	if e.load() != 0 || e.pending() != 0 {
		t.Fatalf("load %v, %d changes left", e.load(), e.pending())
	}
}

// A change whose refresh keeps failing is given up after some attempts. The
// other steps of its batch are done nevertheless.
func TestCountingRefresh_FailingStep(t *testing.T) {
	e := newCountingEnv(t)
	broken, fine := e.activity(2, 40, 100), e.activity(1, 60, 90)
	e.settle()
	e.exec(`CREATE FUNCTION counting_test_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'broken rows'; END $$`)
	e.exec(`CREATE TRIGGER counting_test_fail BEFORE DELETE ON heatmap_lines FOR EACH ROW WHEN (OLD.activity_id = '` + broken + `') EXECUTE FUNCTION counting_test_fail()`)
	t.Cleanup(func() {
		_, _ = e.db.Pool.Exec(context.Background(), `DROP FUNCTION counting_test_fail() CASCADE`)
	})
	e.exec(`UPDATE activities SET exclude_from_heatmap = true, exclude_from_stats = true WHERE id = ANY($1::uuid[])`, []string{broken, fine})
	e.db.StartCountingRefresh(t.Context(), e.user)
	for attempt := range countingRefreshAttempts {
		if e.pending() != 2 {
			t.Fatalf("attempt %d: %d changes, want both", attempt, e.pending())
		}
		if n := drainCountingRefresh(t, e.h, e.user); n != 1 {
			t.Fatalf("attempt %d: %d runs, want one", attempt, n)
		}
		if e.heat(fine) || e.load() != 0 {
			t.Fatalf("attempt %d: heat %v, load %v", attempt, e.heat(fine), e.load())
		}
		e.exec(`UPDATE background_jobs SET lease_until = NOW() - interval '1 second' WHERE user_id = $1 AND status = 'running'`, e.user)
	}
	if e.pending() != 0 || e.runningJobs() != 0 || !e.heat(broken) {
		t.Fatalf("%d changes, %d jobs, heat %v; want the changes given up", e.pending(), e.runningJobs(), e.heat(broken))
	}
}

// If the activities cannot be read, the training load curve stays as it is and
// the change waits for the next attempt.
func TestCountingRefresh_UnreadableActivitiesKeepCurve(t *testing.T) {
	e := newCountingEnv(t)
	excluded := e.activity(2, 40, 100)
	e.activity(1, 60, 90)
	e.settle()
	working := e.h.PMC
	e.h.PMC = &pmc.Service{DB: &database.DB{Pool: testdb.OpenFailing(t, "MIN(started_at)")}}
	e.exec(`UPDATE activities SET exclude_from_stats = true WHERE id = $1`, excluded)
	e.db.StartCountingRefresh(t.Context(), e.user)
	drainCountingRefresh(t, e.h, e.user)
	if e.load() != 100 || e.pending() != 1 || e.runningJobs() != 1 {
		t.Fatalf("load %v, %d changes, %d jobs; want the old curve and another attempt", e.load(), e.pending(), e.runningJobs())
	}
	e.h.PMC = working
	e.exec(`UPDATE background_jobs SET lease_until = NOW() - interval '1 second' WHERE user_id = $1 AND status = 'running'`, e.user)
	drainCountingRefresh(t, e.h, e.user)
	if e.load() != 60 || e.pending() != 0 {
		t.Fatalf("load %v, %d changes after the next attempt", e.load(), e.pending())
	}
}

// An activity whose heatmap rows keep ending the process is left out, and the
// rest of the batch is refreshed.
func TestCountingRefresh_SkipsCrashingActivity(t *testing.T) {
	e := newCountingEnv(t)
	broken, fine := e.activity(2, 40, 100), e.activity(1, 60, 90)
	e.settle()
	e.exec(`UPDATE activities SET exclude_from_heatmap = true WHERE id = ANY($1::uuid[])`, []string{broken, fine})
	e.db.StartCountingRefresh(t.Context(), e.user)
	e.exec(`UPDATE background_jobs SET lease_claims = $2, lease_item = $3 WHERE user_id = $1 AND status = 'running'`,
		e.user, database.LeaseJobMaxCrashes, broken)
	drainCountingRefresh(t, e.h, e.user)
	if !e.heat(broken) || e.heat(fine) || e.pending() != 0 || e.runningJobs() != 0 {
		t.Fatalf("heat %v/%v, %d changes, %d jobs", e.heat(broken), e.heat(fine), e.pending(), e.runningJobs())
	}
}

// Steps that keep ending the process are left out for their batch, also two of
// them, and a pause does not forget them. Later changes are refreshed again.
func TestCountingRefresh_SkipsCrashingSteps(t *testing.T) {
	e := newCountingEnv(t)
	id := e.activity(1, 60, 100)
	e.settle()
	exclude := func(on bool) {
		t.Helper()
		e.exec(`UPDATE activities SET exclude_from_heatmap = $2, exclude_from_stats = $2 WHERE id = $1`, id, on)
		e.db.StartCountingRefresh(t.Context(), e.user)
	}
	// The claim as a worker leaves it whose process ended in the step.
	died := func(item string) {
		t.Helper()
		e.exec(`UPDATE background_jobs SET lease_claims = $2, lease_item = $3 WHERE user_id = $1 AND status = 'running'`,
			e.user, database.LeaseJobMaxCrashes, item)
	}
	exclude(true)
	unlock, err := e.h.PMC.LockRecalc(t.Context(), e.user)
	if err != nil {
		t.Fatal(err)
	}
	died(id)
	drainCountingRefresh(t, e.h, e.user) // the curve is busy, the job pauses
	unlock()
	e.exec(`UPDATE background_jobs SET lease_until = NOW() - interval '1 second' WHERE user_id = $1 AND status = 'running'`, e.user)
	died("curve")
	drainCountingRefresh(t, e.h, e.user)
	if !e.heat(id) || e.load() != 60 || e.pending() != 0 || e.runningJobs() != 0 {
		t.Fatalf("heat %v, load %v, %d changes, %d jobs", e.heat(id), e.load(), e.pending(), e.runningJobs())
	}
	exclude(false)
	exclude(true)
	drainCountingRefresh(t, e.h, e.user)
	if e.heat(id) || e.load() != 0 || e.pending() != 0 {
		t.Fatalf("after a later change: heat %v, load %v, %d changes", e.heat(id), e.load(), e.pending())
	}
}

// Every step is the item in progress while it runs, so that a worker that takes
// over knows which one ended the process. A panic is a failure of its step.
func TestCountingRun_Step(t *testing.T) {
	e := newCountingEnv(t)
	id := e.activity(1, 60, 100)
	e.settle()
	e.exec(`UPDATE activities SET exclude_from_stats = true WHERE id = $1`, id)
	e.db.StartCountingRefresh(t.Context(), e.user)
	job := claimCountingRefresh(t, e.db, e.user)
	run := e.db.StartLeaseRun(t.Context(), job, "test-worker", time.Minute, func() database.LeaseState { return database.LeaseState{} })
	defer run.Close()
	c := &countingRun{h: e.h, run: run, job: job, state: &countingRefreshState{Skipped: []string{"ranks"}}}
	for _, item := range []string{"gear", "ranks"} {
		if err := c.step(item, func() []error {
			if n := e.count(`SELECT count(*) FROM background_jobs WHERE id = $1 AND lease_item = $2`, job.ID, item); n != 1 {
				t.Errorf("%s is not the item in progress", item)
			}
			panic("broken projection")
		}); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.failed) != 1 || !errors.Is(c.failed[0], database.ErrLeaseItemPanicked) {
		t.Fatalf("failed steps: %v, want the panic of one", c.failed)
	}
}

// The server stopped before the delete refreshed the gear: the job does it,
// although the links of the activity are gone.
func TestCountingRefresh_GearOfDeletedActivity(t *testing.T) {
	e := newCountingEnv(t)
	gone, _ := e.activity(2, 40, 100), e.activity(1, 60, 90)
	e.settle()
	uses := func() int { return e.count(`SELECT total_activities FROM gear WHERE id = $1`, e.gear) }
	if uses() != 2 {
		t.Fatalf("%d uses before, want 2", uses())
	}
	e.exec(`DELETE FROM activities WHERE id = $1`, gone)
	e.db.StartCountingRefresh(t.Context(), e.user)
	drainCountingRefresh(t, e.h, e.user)
	if uses() != 1 {
		t.Fatalf("%d uses after the delete, want 1", uses())
	}
}

func TestCountingRefreshState_RetryAfter(t *testing.T) {
	broken := errors.New("broken rows")
	deadlock := fmt.Errorf("segment ranks: %w", &pgconn.PgError{Code: "40P01"})
	busy := fmt.Errorf("recalculate PMC: %w", pmc.ErrRecalcLockTimeout)
	for _, tc := range []struct {
		name     string
		failed   []error
		attempts int
	}{
		{"permanent", []error{broken}, countingRefreshAttempts},
		{"passing", []error{deadlock}, countingRefreshPassingAttempts},
		{"permanent first", []error{broken, deadlock}, countingRefreshPassingAttempts},
		{"passing first", []error{deadlock, broken}, countingRefreshPassingAttempts},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s countingRefreshState
			last := time.Duration(0)
			for try := 1; ; try++ {
				delay, again := s.retryAfter(tc.failed)
				if !again {
					if try != tc.attempts {
						t.Fatalf("given up after %d attempts, want %d", try, tc.attempts)
					}
					return
				}
				if try >= tc.attempts || delay < max(last, countingRefreshRetryDelay) || delay > countingRefreshMaxRetryDelay {
					t.Fatalf("attempt %d: pause %v after %v", try, delay, last)
				}
				last = delay
			}
		})
	}
	var s countingRefreshState
	for range countingRefreshPassingAttempts + 1 {
		if delay, again := s.retryAfter([]error{broken, busy}); !again || delay != countingRefreshRetryDelay {
			t.Fatalf("busy curve: %v, %v", delay, again)
		}
	}
	// What is left after a passing error is over counts from the attempts made.
	s.Attempts = countingRefreshAttempts
	if _, again := s.retryAfter([]error{broken}); again {
		t.Fatal("a permanent error is tried again after enough attempts")
	}
}

// A job refreshes the results of its own user only, and one whose parameters
// name another account refuses to run.
func TestCountingRefresh_KeepsAccountsApart(t *testing.T) {
	e, other := newCountingEnv(t), newCountingEnv(t)
	mine, theirs := e.activity(1, 40, 100), other.activity(1, 60, 100)
	e.settle()
	other.settle()
	e.exec(`UPDATE activities SET exclude_from_heatmap = true, exclude_from_stats = true WHERE id = ANY($1::uuid[])`, []string{mine, theirs})
	e.db.StartCountingRefresh(t.Context(), e.user)
	drainCountingRefresh(t, e.h, e.user)
	if e.heat(mine) || e.load() != 0 || e.pending() != 0 {
		t.Fatalf("own results: heat %v, load %v, %d changes", e.heat(mine), e.load(), e.pending())
	}
	if !other.heat(theirs) || other.load() != 60 || other.pending() != 1 {
		t.Fatalf("other account: heat %v, load %v, %d changes", other.heat(theirs), other.load(), other.pending())
	}

	params, _ := json.Marshal(database.UserLeaseJobParams{UserID: other.user})
	if _, started, err := e.db.InsertLeaseJob(t.Context(), e.user, database.JobTypeCountingRefresh, params); err != nil || !started {
		t.Fatalf("insert: %v %v", started, err)
	}
	drainCountingRefresh(t, e.h, e.user)
	if n := e.count(`SELECT count(*) FROM background_jobs WHERE user_id = $1 AND job_type = 'counting_refresh' AND status = 'failed'`, e.user); n != 1 || other.pending() != 1 {
		t.Fatalf("%d failed jobs, %d changes of the other account", n, other.pending())
	}
}

// Switching an exclusion while the multisport parent is deleted must not
// deadlock, and both changes reach the stored results.
func TestCountingRefresh_ToggleDuringParentDelete(t *testing.T) {
	e := newCountingEnv(t)
	for range 5 {
		parent, first, second := e.activity(3, 0, 300), e.activity(3, 40, 100), e.activity(3, 60, 90)
		e.exec(`UPDATE activities SET sport_type = 'multisport' WHERE id = $1`, parent)
		e.exec(`UPDATE activities SET parent_id = $1 WHERE id = ANY($2::uuid[])`, parent, []string{first, second})
		e.settle()
		start, errs := make(chan struct{}), make(chan error, 3)
		for _, id := range []string{first, second} {
			go func() {
				<-start
				_, err := e.db.UpdateActivity(context.Background(), id, e.user, &model.ActivityUpdate{ExcludeFromStats: new(true)})
				errs <- err
			}()
		}
		go func() {
			<-start
			ids := slices.Sorted(slices.Values([]string{parent, first, second}))
			errs <- e.db.DeleteActivitySelection(context.Background(), e.user, parent, ids, false)
		}()
		close(start)
		for range cap(errs) {
			if err := <-errs; err != nil && !errors.Is(err, pgx.ErrNoRows) && !strings.Contains(err.Error(), "not found") {
				t.Fatal(err)
			}
		}
		drainCountingRefresh(t, e.h, e.user)
		if e.load() != 0 || e.pending() != 0 {
			t.Fatalf("load %v, %d changes left", e.load(), e.pending())
		}
		e.exec(`DELETE FROM activities WHERE user_id = $1`, e.user)
	}
}

// Changes of accounts that no longer exist start no job and are removed.
func TestCountingRefresh_RemovesOrphans(t *testing.T) {
	e := newCountingEnv(t)
	e.exec(`INSERT INTO counting_changes (user_id, activity_id) VALUES ('00000000-0000-4000-8000-000000000001', gen_random_uuid())`)
	if _, err := e.db.EnsureCountingRefreshJobs(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM counting_changes WHERE user_id = '00000000-0000-4000-8000-000000000001'`); n != 0 {
		t.Fatalf("%d changes of a missing account", n)
	}
}

// An account that is removed for good leaves no gap in the ranks of others.
func TestCountingRefresh_PurgedAccount(t *testing.T) {
	e := newCountingEnv(t)
	first, second := e.activity(2, 40, 100), e.activity(1, 60, 110)
	gone := insertTestUser(t, e.db.Pool)
	record := insertTestActivityAt(t, e.db.Pool, gone, time.Now().UTC().AddDate(0, 0, -3))
	effort := insertTestEffortForActivity(t, e.db.Pool, e.segment, lookupLatestTestSegmentVersion(t, e.db.Pool, e.segment), record, gone, false)
	e.exec(`UPDATE activities SET visibility = 'public' WHERE id = $1`, record)
	e.exec(`UPDATE segment_efforts SET elapsed_time_s = 50, sport_type = 'running' WHERE id = $1`, effort)
	e.settle()
	e.wantRanks(map[string]int{record: 1, first: 2, second: 3})

	e.exec(`UPDATE users SET deleted_at = now() - interval '31 days' WHERE id = $1`, gone)
	if err := e.db.DeleteUserData(t.Context(), gone, nil); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM counting_changes WHERE user_id = $1`, gone); n != 0 || e.pending() != 1 {
		t.Fatalf("%d changes of the removed account, %d of the other; want 0 and 1", n, e.pending())
	}
	if _, err := e.db.EnsureCountingRefreshJobs(t.Context()); err != nil {
		t.Fatal(err)
	}
	drainCountingRefresh(t, e.h, e.user)
	e.wantRanks(map[string]int{first: 1, second: 2})
	if e.load() != 100 || !e.heat(first) {
		t.Fatalf("own results changed: load %v, heat %v", e.load(), e.heat(first))
	}
}

// The job runs for an account that is marked as deleted, or restored, and
// updates the segments it rode, also those nobody else rode.
func TestCountingRefresh_DeletedAccount(t *testing.T) {
	e := newCountingEnv(t)
	owner := insertTestUser(t, e.db.Pool)
	alone := insertTestSegment(t, e.db.Pool, owner, TestSegmentOpts{})
	shared := e.segment
	gone := e.activity(2, 40, 50)
	effort := insertTestEffortForActivity(t, e.db.Pool, alone, lookupLatestTestSegmentVersion(t, e.db.Pool, alone), gone, e.user, false)
	other := insertTestActivityAt(t, e.db.Pool, owner, time.Now().UTC().AddDate(0, 0, -3))
	e.exec(`UPDATE activities SET visibility = 'public' WHERE id = $1`, other)
	insertTestEffortForActivity(t, e.db.Pool, shared, lookupLatestTestSegmentVersion(t, e.db.Pool, shared), other, owner, false)
	e.exec(`UPDATE segment_efforts SET sport_type = 'running', sub_type = 'generic' WHERE segment_id = $1`, shared)
	for _, id := range []string{shared, alone} {
		if err := e.db.UpdateSegmentEffortRanks(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	e.settle()
	counts := func(segmentID string) int {
		t.Helper()
		return e.count(`SELECT effort_count FROM segments WHERE id = $1 AND effort_count = athlete_count`, segmentID)
	}
	refresh := func() {
		t.Helper()
		if n := e.pending(); n != 1 {
			t.Fatalf("%d changes, want one of the account", n)
		}
		// The curve does not depend on the account, so a busy one is no obstacle.
		unlock, err := e.h.PMC.LockRecalc(t.Context(), e.user)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		if _, err := e.db.EnsureCountingRefreshJobs(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := drainCountingRefresh(t, e.h, e.user); n != 1 || e.pending() != 0 {
			t.Fatalf("%d jobs, %d changes left", n, e.pending())
		}
		if n := e.count(`SELECT count(*) FROM background_jobs WHERE user_id = $1 AND job_type = 'counting_refresh' AND status = 'failed'`, e.user); n != 0 {
			t.Fatalf("%d failed jobs", n)
		}
	}
	e.wantRanks(map[string]int{gone: 1, other: 2})

	e.exec(`UPDATE users SET deleted_at = now(), is_active = false WHERE id = $1`, e.user)
	refresh()
	e.wantRanks(map[string]int{gone: 0, other: 1})
	if counts(shared) != 1 || counts(alone) != 0 {
		t.Fatalf("deleted: %d and %d efforts, want 1 and 0", counts(shared), counts(alone))
	}
	if n := e.count(`SELECT count(*) FROM segment_efforts WHERE id = $1 AND is_personal_best`, effort); n != 1 {
		t.Error("the efforts of the account have to keep their own ranks")
	}

	e.exec(`UPDATE users SET deleted_at = NULL, is_active = true WHERE id = $1`, e.user)
	refresh()
	e.wantRanks(map[string]int{gone: 1, other: 2})
	if counts(shared) != 2 || counts(alone) != 1 || e.load() != 40 || !e.heat(gone) {
		t.Fatalf("restored: %d and %d efforts, load %v, heat %v", counts(shared), counts(alone), e.load(), e.heat(gone))
	}
}

// The job also rebuilds the stored numbers of what the account wrote about and
// of the collections its objects are in.
func TestCountingRefresh_DeletedAccountSummaries(t *testing.T) {
	e := newCountingEnv(t)
	owner := insertTestUser(t, e.db.Pool)
	place, collection := uuid.NewString(), uuid.NewString()
	t.Cleanup(func() {
		for _, sql := range []string{
			`DELETE FROM target_overlay_summary_projection WHERE subject_id = $1`,
			`DELETE FROM target_places WHERE id = $1`,
			`DELETE FROM target_collections WHERE id = $1`,
		} {
			for _, id := range []string{place, collection} {
				if _, err := e.db.Pool.Exec(context.Background(), sql, id); err != nil {
					t.Error(err)
				}
			}
		}
	})
	e.exec(`INSERT INTO target_places (id, owner_user_id, name, place_kind, geom, visibility, origin_key)
		VALUES ($1, $2, 'Test place', 'custom', ST_SetSRID(ST_MakePoint(10, 1), 4326), 'public', 'test')`, place, e.user)
	e.exec(`INSERT INTO target_collections (id, owner_user_id, name, collection_kind, visibility, origin_key)
		VALUES ($1, $2, 'Test tour', 'custom', 'public', 'test')`, collection, owner)
	e.exec(`INSERT INTO target_collection_members (collection_id, member_kind, member_id, origin_key) VALUES ($1, 'place', $2, 'test')`, collection, place)
	e.exec(`INSERT INTO target_user_content (overlay_subject_kind, subject_id, user_id, content_kind, payload, visibility)
		VALUES ('collection', $1, $2, 'comment', '{"text":"Test"}', 'public')`, collection, e.user)
	if err := e.db.RebuildTargetOverlaySummary(t.Context(), "collection", collection, nil); err != nil {
		t.Fatal(err)
	}
	e.settle()
	for _, step := range []struct {
		sql  string
		want int
	}{
		{`UPDATE users SET deleted_at = now(), is_active = false WHERE id = $1`, 0},
		{`UPDATE users SET deleted_at = NULL, is_active = true WHERE id = $1`, 1},
	} {
		e.exec(step.sql, e.user)
		if _, err := e.db.EnsureCountingRefreshJobs(t.Context()); err != nil {
			t.Fatal(err)
		}
		drainCountingRefresh(t, e.h, e.user)
		comments := e.count(`SELECT public_comment_count FROM target_overlay_summary_projection WHERE subject_id = $1`, collection)
		members := e.count(`SELECT owner_member_count FROM target_collection_summary_projection WHERE collection_id = $1`, collection)
		if comments != step.want || members != step.want || e.pending() != 0 {
			t.Errorf("%s: %d comments, %d members, %d changes left; want %d, %d and 0", step.sql, comments, members, e.pending(), step.want, step.want)
		}
	}
}

// An account may be removed for good before its own refresh ran. The counts of
// a segment nobody else rode still follow.
func TestCountingRefresh_PurgeBeforeRefresh(t *testing.T) {
	e := newCountingEnv(t)
	gone := insertTestUser(t, e.db.Pool)
	activity := insertTestActivityAt(t, e.db.Pool, gone, time.Now().UTC().AddDate(0, 0, -3))
	e.exec(`UPDATE activities SET visibility = 'public' WHERE id = $1`, activity)
	insertTestEffortForActivity(t, e.db.Pool, e.segment, lookupLatestTestSegmentVersion(t, e.db.Pool, e.segment), activity, gone, false)
	if err := e.db.UpdateSegmentEffortRanks(t.Context(), e.segment); err != nil {
		t.Fatal(err)
	}
	e.settle()
	e.exec(`UPDATE users SET deleted_at = now() - interval '31 days', is_active = false WHERE id = $1`, gone)
	if err := e.db.DeleteUserData(t.Context(), gone, nil); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM counting_changes WHERE user_id = $1`, gone); n != 0 || e.pending() != 1 {
		t.Fatalf("%d changes of the removed account, %d of the owner; want 0 and 1", n, e.pending())
	}
	if _, err := e.db.EnsureCountingRefreshJobs(t.Context()); err != nil {
		t.Fatal(err)
	}
	drainCountingRefresh(t, e.h, e.user)
	if n := e.count(`SELECT effort_count + athlete_count FROM segments WHERE id = $1`, e.segment); n != 0 {
		t.Fatalf("%d efforts and athletes left", n)
	}
}

// Ranks and counts of segments follow the exclusions and the visibility of the
// activities, also for the other recordings of a group.
func TestCountingRefresh_SegmentRanks(t *testing.T) {
	e := newCountingEnv(t)
	best, next, last := e.activity(1, 60, 90), e.activity(2, 40, 100), e.activity(3, 40, 110)
	e.settle()
	efforts := func() int { return e.count(`SELECT effort_count FROM segments WHERE id = $1`, e.segment) }
	want := func(step string, ranks map[string]int, count int) {
		t.Helper()
		drainCountingRefresh(t, e.h, e.user)
		e.wantRanks(ranks)
		if n := efforts(); n != count || e.pending() != 0 {
			t.Fatalf("%s: %d efforts, want %d; %d changes left", step, n, count, e.pending())
		}
	}
	update := func(id string, u *model.ActivityUpdate) {
		t.Helper()
		if _, err := e.db.UpdateActivity(t.Context(), id, e.user, u); err != nil {
			t.Fatal(err)
		}
	}
	all := map[string]int{best: 1, next: 2, last: 3}
	want("fixture", all, 3)
	update(best, &model.ActivityUpdate{ExcludeFromStats: new(true)})
	want("excluded", map[string]int{best: 0, next: 1, last: 2}, 2)
	update(best, &model.ActivityUpdate{ExcludeFromStats: new(false)})
	want("counted again", all, 3)
	update(best, &model.ActivityUpdate{Visibility: new("private")})
	want("private", map[string]int{best: 0, next: 1, last: 2}, 2)
	update(best, &model.ActivityUpdate{Visibility: new("public")})
	want("public again", all, 3)

	// The primary has no time on the segment. Whether it counts still decides
	// for the group.
	primary := insertGroupRefreshGPSActivity(t, e.db, e.user, e.gear, 1000)
	update(primary, &model.ActivityUpdate{Visibility: new("public")})
	group, err := e.db.GroupRecordings(t.Context(), e.user, []string{primary, best})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.db.SetRecordingGroupPrimary(t.Context(), e.user, group.ID, primary); err != nil {
		t.Fatal(err)
	}
	want("grouped", all, 3)
	update(primary, &model.ActivityUpdate{ExcludeFromStats: new(true)})
	want("primary excluded", map[string]int{best: 0, next: 1, last: 2}, 2)
	update(primary, &model.ActivityUpdate{ExcludeFromStats: new(false)})
	want("primary counted again", all, 3)
	update(primary, &model.ActivityUpdate{Visibility: new("private")})
	want("primary private", map[string]int{best: 0, next: 1, last: 2}, 2)

	// Two devices with a time each: the primary counts.
	if err := e.db.DissolveRecordingGroup(t.Context(), e.user, group.ID); err != nil {
		t.Fatal(err)
	}
	want("group dissolved", all, 3)
	group, err = e.db.GroupRecordings(t.Context(), e.user, []string{best, next})
	if err != nil {
		t.Fatal(err)
	}
	for _, primary := range []string{next, best, next} {
		if err := e.db.SetRecordingGroupPrimary(t.Context(), e.user, group.ID, primary); err != nil {
			t.Fatal(err)
		}
		ranks := map[string]int{best: 0, next: 0, last: 2}
		ranks[primary] = 1
		want("primary with a time", ranks, 2)
	}
	if err := e.db.DissolveRecordingGroup(t.Context(), e.user, group.ID); err != nil {
		t.Fatal(err)
	}
	want("two devices dissolved", all, 3)
}

func TestCountingRefresh_AreasOfGroup(t *testing.T) {
	e := newCountingEnv(t)
	primary, secondary := e.activity(1, 40, 100), e.activity(1, 60, 100)
	group, err := e.db.GroupRecordings(t.Context(), e.user, []string{primary, secondary})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.db.SetRecordingGroupPrimary(t.Context(), e.user, group.ID, primary); err != nil {
		t.Fatal(err)
	}
	e.settle()
	edit := func(c model.Counting) {
		t.Helper()
		if _, err := e.db.UpdateActivity(t.Context(), primary, e.user, &model.ActivityUpdate{Counting: c}); err != nil {
			t.Fatal(err)
		}
		drainCountingRefresh(t, e.h, e.user)
	}
	if !e.heat(primary) || !e.heat(secondary) {
		t.Fatal("expected both devices to start with a stored track")
	}
	edit(model.Counting{"totals": false, "heatmap": false})
	if e.heat(primary) || e.heat(secondary) || e.load() != 40 || groupRefreshGearActivities(t, e.db.Pool, e.gear) != 1 {
		t.Fatal("heatmap exclusion must clear both tracks but leave load and usage intact")
	}
	edit(model.Counting{"gear": false})
	if groupRefreshGearActivities(t, e.db.Pool, e.gear) != 0 || e.load() != 40 {
		t.Fatal("turning off usage should only remove the gear contribution")
	}
	edit(model.Counting{"load": false, "heatmap": true, "gear": true})
	if !e.heat(primary) || e.load() != 0 || groupRefreshGearActivities(t, e.db.Pool, e.gear) != 1 {
		t.Fatal("restoring usage and the primary track must not restore load")
	}
}

// The first storage call lets an independent writer finish before the
// pending file lands. This forces the race without relying on timings.
type interleavedCompanionFS struct {
	sportFlowShadowFS
	beforeWrite func() error
}

func (fs *interleavedCompanionFS) PutCompanion(ctx context.Context, userID, fileID, suffix string, data []byte) error {
	if change := fs.beforeWrite; change != nil {
		fs.beforeWrite = nil
		if err := change(); err != nil {
			return err
		}
	}
	return fs.sportFlowShadowFS.PutCompanion(ctx, userID, fileID, suffix, data)
}

// A worker from before automatic exclusions can acknowledge all ordinary
// counting changes. Its successor must still find and rewrite the companion.
func TestCountingRefresh_AutomaticPrimaryCompanion(t *testing.T) {
	e := newCountingEnv(t)
	fs := sportFlowShadowFS{mu: &sync.Mutex{}, blobs: map[string][]byte{}, metas: map[string][]byte{}}
	e.h.ShadowFS = fs
	ids := []string{e.activity(1, 50, 100), e.activity(1, 50, 100)}
	files := make(map[string]string)
	for i, id := range ids {
		fileID := uuid.NewString()
		files[id] = fileID
		e.exec(`INSERT INTO user_files (id, user_id, file_type, file_name, content_type,
			storage_backend, storage_path, size_bytes, file_hash, has_sidecar, status)
			VALUES ($1, $2, 'activity', 'ride.fit', 'application/octet-stream', 'local', $3, 1, $3, false, 'active')`, fileID, e.user, "ride-"+fileID)
		e.exec(`UPDATE activities SET file_id=$1, exclude_from_load=$2, exclude_from_gear=$3, exclude_from_records=true WHERE id=$4`, fileID, i == 0, i == 1, id)
	}
	group, err := e.db.GroupRecordings(t.Context(), e.user, ids)
	if err != nil || group.PrimaryActivityID == nil {
		t.Fatalf("group recordings: %v, %v", group, err)
	}
	e.exec(`DELETE FROM counting_changes WHERE user_id=$1`, e.user)
	e.exec(`DELETE FROM background_jobs WHERE user_id=$1 AND job_type='counting_refresh'`, e.user)
	if n, err := e.db.CountCountingChanges(t.Context(), e.user); err != nil || n != 1 {
		t.Fatalf("pending: %d, %v", n, err)
	}
	primary := *group.PrimaryActivityID
	other := &Handler{DB: e.db, ShadowFS: fs}
	e.h.ShadowFS = &interleavedCompanionFS{sportFlowShadowFS: fs, beforeWrite: func() error {
		if err := e.db.DeleteBestEffortExclusion(t.Context(), e.user, primary, database.AllEffortCategories); err != nil {
			return err
		}
		return other.writeActivityMetaCompanion(t.Context(), e.user, primary)
	}}
	if _, err := e.db.EnsureCountingRefreshJobs(t.Context()); err != nil {
		t.Fatal(err)
	}
	if drainCountingRefresh(t, e.h, e.user) != 1 {
		t.Fatal("missing companion refresh")
	}
	if n, err := e.db.CountCountingChanges(t.Context(), e.user); err != nil || n != 0 {
		t.Fatalf("left: %d, %v", n, err)
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	var meta struct {
		Counting model.Counting `json:"counting"`
	}
	raw := fs.metas[files[*group.PrimaryActivityID]+".meta"]
	if err := json.Unmarshal(raw, &meta); err != nil || !meta.Counting["records"] || !meta.Counting["totals"] || meta.Counting["load"] || meta.Counting["gear"] || len(fs.metas) != 1 {
		t.Fatalf("companion: %s, %v", raw, err)
	}
}
