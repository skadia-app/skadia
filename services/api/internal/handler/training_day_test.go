package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
)

// trainingDayEnv has two activities around midnight UTC. "moving" has no
// recorded zone and an average power that gives a training load of 100;
// "fixed" recorded its own offset.
type trainingDayEnv struct {
	h                  *Handler
	uid, moving, fixed string
	start              time.Time
}

func newTrainingDayEnv(t *testing.T) *trainingDayEnv {
	t.Helper()
	pool := fusionTestPool(t)
	e := &trainingDayEnv{h: newTestHandler(t, pool), uid: insertTestUser(t, pool),
		moving: uuid.NewString(), fixed: uuid.NewString(),
		start: time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -3).Add(23*time.Hour + 30*time.Minute)}
	e.h.PMC = &pmc.Service{DB: e.h.DB}
	if _, err := pool.Exec(t.Context(), `UPDATE users SET ftp_w = 200 WHERE id = $1`, e.uid); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO activities (id, user_id, sport_type, started_at, moving_time_s, avg_power_w, computed_tss, timezone)
		VALUES ($1, $3, 'cycling', $4, 3600, 200, 100, NULL),
		       ($2, $3, 'cycling', $4::timestamptz + interval '5 minutes', 3600, 100, 25, '-03:00')`,
		e.moving, e.fixed, e.uid, e.start); err != nil {
		t.Fatal(err)
	}
	if err := e.h.PMC.RecalculatePMC(t.Context(), e.uid, e.start); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *trainingDayEnv) checkDays(t *testing.T, first, second float64) {
	t.Helper()
	days, err := e.h.DB.GetPMCRange(t.Context(), e.uid, e.start, e.start.AddDate(0, 0, 1))
	if err != nil || len(days) != 2 || days[0].TSS != first || days[1].TSS != second {
		t.Fatalf("want load %v then %v, got %+v, %v", first, second, days, err)
	}
}

func (e *trainingDayEnv) checkQueued(t *testing.T, want ...string) {
	t.Helper()
	rows, err := e.h.DB.Pool.Query(t.Context(), `
		SELECT activity_id::text FROM activity_derived_recompute_queue WHERE user_id = $1 AND recompute_derived`, e.uid)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("queued activities = %v, want %v", got, want)
	}
}

func TestBackfillTimezonesMovesTrainingDays(t *testing.T) {
	e := newTrainingDayEnv(t)
	// The fixed offset becomes a named zone on the same day.
	if _, err := e.h.DB.Pool.Exec(t.Context(), `
		UPDATE activities SET has_gps = false, is_virtual = false,
		       location_lat = CASE WHEN id = $1 THEN 35.68 ELSE -23.55 END,
		       location_lng = CASE WHEN id = $1 THEN 139.69 ELSE -46.63 END
		WHERE user_id = $2`, e.moving, e.uid); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/backfill-timezones", nil)
	req = req.WithContext(context.WithValue(t.Context(), middleware.UserIDKey, e.uid))
	rr := httptest.NewRecorder()
	e.h.BackfillTimezones(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"updated":2`) {
		t.Fatalf("backfill: %d %s", rr.Code, rr.Body.String())
	}
	e.checkQueued(t, e.moving)
	drainQueuedRecompute(t, t.Context(), e.h, e.uid)
	e.checkDays(t, 25, 100)
}

func TestSetActivityTimezonesLeavesOutUnknownZones(t *testing.T) {
	e := newTrainingDayEnv(t)
	other := newTrainingDayEnv(t)
	n, err := e.h.DB.SetActivityTimezones(t.Context(), e.uid, map[string]string{
		e.moving: "Asia/Tokyo", e.fixed: "Nowhere/Land", other.moving: "Asia/Tokyo"})
	if n != 1 || !errors.Is(err, database.ErrUnknownTimeZone) {
		t.Fatalf("updated %d, err %v; want 1 and an unknown zone", n, err)
	}
	e.checkQueued(t, e.moving)
	other.checkQueued(t)
}

func TestSetActivityTimezoneReportsMissingActivity(t *testing.T) {
	e, other := newTrainingDayEnv(t), newTrainingDayEnv(t)
	n, err := e.h.DB.SetActivityTimezones(t.Context(), e.uid, map[string]string{other.moving: "Asia/Tokyo"})
	if n != 0 || err != nil {
		t.Fatalf("activity of another user: updated %d, err %v", n, err)
	}
	other.checkQueued(t)
}

// The load of an activity hidden from the curve can also depend on its day.
func TestTimezoneChangeRecomputesExcludedActivity(t *testing.T) {
	e := newTrainingDayEnv(t)
	if _, err := e.h.DB.Pool.Exec(t.Context(), `UPDATE activities SET exclude_from_stats = true WHERE id = $1`, e.moving); err != nil {
		t.Fatal(err)
	}
	if err := e.h.DB.SetActivityTimezone(t.Context(), e.uid, e.moving, "Asia/Tokyo"); err != nil {
		t.Fatal(err)
	}
	e.checkQueued(t, e.moving)
}

// A stored zone the database does not know must not block a valid one.
func TestSetActivityTimezoneReplacesUnknownZone(t *testing.T) {
	e := newTrainingDayEnv(t)
	if _, err := e.h.DB.Pool.Exec(t.Context(), `UPDATE activities SET timezone = 'Mars/Base' WHERE id = $1`, e.moving); err != nil {
		t.Fatal(err)
	}
	if err := e.h.DB.SetActivityTimezone(t.Context(), e.uid, e.moving, "Asia/Tokyo"); err != nil {
		t.Fatalf("replace activity zone: %v", err)
	}
	e.checkQueued(t, e.moving)
	drainQueuedRecompute(t, t.Context(), e.h, e.uid)
	e.checkDays(t, 25, 100)
}

// A zone the database does not know for one position is no failure of the
// activity: it keeps the zone it has, as in an import.
func TestSetActivityTimezoneLeavesOutUnknownZone(t *testing.T) {
	e := newTrainingDayEnv(t)
	if err := e.h.DB.SetActivityTimezone(t.Context(), e.uid, e.fixed, "Nowhere/Land"); err != nil {
		t.Fatal(err)
	}
	var zone string
	if err := e.h.DB.Pool.QueryRow(t.Context(), `SELECT timezone FROM activities WHERE id = $1`, e.fixed).Scan(&zone); err != nil || zone != "-03:00" {
		t.Fatalf("zone %q, %v; want the recorded one", zone, err)
	}
	e.checkQueued(t)
}

// One activity with a zone the database does not know must not stop the curve
// of the account. It counts for its day in the account zone.
func TestTrainingDaysWithUnknownStoredZones(t *testing.T) {
	e := newTrainingDayEnv(t)
	for _, tc := range []struct {
		name, activity, account string
		first, second           float64
	}{
		{"activity", "Mars/Base", "Europe/Berlin", 25, 100},
		{"account", "", "Mars/Base", 125, 0},
		{"both", "Mars/Base", "Mars/Orbit", 125, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := e.h.DB.Pool.Exec(t.Context(), `
				WITH u AS (UPDATE users SET timezone = $3 WHERE id = $1)
				UPDATE activities SET timezone = NULLIF($4, '') WHERE id = $2`, e.uid, e.moving, tc.account, tc.activity); err != nil {
				t.Fatal(err)
			}
			if err := e.h.PMC.RecalculatePMC(t.Context(), e.uid, e.start); err != nil {
				t.Fatal(err)
			}
			e.checkDays(t, tc.first, tc.second)
			day, err := e.h.DB.ActivityDay(t.Context(), e.uid, e.moving, e.start)
			want := e.start
			if tc.second > 0 {
				want = want.AddDate(0, 0, 1)
			}
			if err != nil || day != want.Format(time.DateOnly) {
				t.Fatalf("activity day %s, %v; want %s", day, err, want.Format(time.DateOnly))
			}
		})
	}
}

// The batch recalculates the curve after its activities. If another
// recalculation holds the lock then, no activity is at fault: every row keeps
// its attempts and the job pauses.
func TestStreamRecompute_BusyCurveAtBatchEnd(t *testing.T) {
	e := newTrainingDayEnv(t)
	if n, err := e.h.DB.SetActivityTimezones(t.Context(), e.uid, map[string]string{
		e.moving: "Asia/Tokyo", e.fixed: "Asia/Tokyo"}); n != 2 || err != nil {
		t.Fatalf("change zones: %d, %v", n, err)
	}
	unlock, err := e.h.PMC.LockRecalc(t.Context(), e.uid)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	e.h.PMC.LockWait = 50 * time.Millisecond

	claim := func(worker string) *database.LeaseJob {
		job, err := e.h.DB.ClaimUserLeaseJob(t.Context(), worker, e.uid, []string{database.JobTypeStreamRecompute}, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	job := claim("test-worker/busy")
	if job == nil {
		t.Fatal("no job for the moved activities")
	}
	if err := e.h.runStreamRecomputeJob(t.Context(), job, "test-worker/busy", time.Minute); err != nil {
		t.Fatal(err)
	}
	var kept int
	if err := e.h.DB.Pool.QueryRow(t.Context(), `
		SELECT count(*) FROM activity_derived_recompute_queue
		WHERE user_id = $1 AND attempts = 0 AND last_error IS NULL`, e.uid).Scan(&kept); err != nil || kept != 2 {
		t.Fatalf("%d rows without a failed attempt, %v; want 2", kept, err)
	}
	if claim("test-worker/early") != nil {
		t.Fatal("the job can be claimed without a pause")
	}

	unlock()
	if _, err := e.h.DB.Pool.Exec(t.Context(), `
		UPDATE background_jobs SET lease_until = NOW() - interval '1 second' WHERE user_id = $1`, e.uid); err != nil {
		t.Fatal(err)
	}
	drainQueuedRecompute(t, t.Context(), e.h, e.uid)
	e.checkQueued(t)
	e.checkDays(t, 0, 125)
}
