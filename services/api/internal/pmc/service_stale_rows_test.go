package pmc

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func insertCurveUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var user string
	name := "pmc-curve-" + uuid.NewString()
	if err := pool.QueryRow(t.Context(), `
		INSERT INTO users (username, email, registration_source) VALUES ($1, $2, 'test') RETURNING id::text`,
		name, name+"@example.test").Scan(&user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user) })
	return user
}

func insertCurveActivity(t *testing.T, pool *pgxpool.Pool, user string, daysAgo int, load float64) string {
	t.Helper()
	var id string
	started := time.Now().UTC().AddDate(0, 0, -daysAgo)
	if err := pool.QueryRow(t.Context(), `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, computed_tss)
		VALUES ($1, 'cycling', $2, $3, $4) RETURNING id::text`,
		user, started, started.Add(time.Hour), load).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

type storedCurve struct {
	rows        int
	first       time.Time
	load, peak  float64
	seededFirst float64
}

func readCurve(t *testing.T, pool *pgxpool.Pool, user string) storedCurve {
	t.Helper()
	var c storedCurve
	if err := pool.QueryRow(t.Context(), `
		SELECT count(*), COALESCE(min(date), 'epoch'::date), COALESCE(sum(tss), 0), COALESCE(max(ctl), 0),
		       COALESCE((array_agg(ctl ORDER BY date))[1], 0)
		FROM pmc_daily WHERE user_id = $1 AND sport_group = '__combined__'`, user).
		Scan(&c.rows, &c.first, &c.load, &c.peak, &c.seededFirst); err != nil {
		t.Fatal(err)
	}
	return c
}

// The curve starts 42 days before the first activity. Without that activity
// it starts later: the days before must go, and the first remaining day must
// not continue from them.
func TestRecalculatePMCDropsDaysBeforeTheFirstActivity(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	svc := &Service{DB: &database.DB{Pool: pool}}
	user, fresh := insertCurveUser(t, pool), insertCurveUser(t, pool)

	oldest := insertCurveActivity(t, pool, user, 70, 300)
	insertCurveActivity(t, pool, user, 10, 50)
	insertCurveActivity(t, pool, fresh, 10, 50)
	if err := svc.RecalculatePMC(ctx, user, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := readCurve(t, pool, user); got.load != 350 {
		t.Fatalf("load before = %.0f, want 350", got.load)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM activities WHERE id = $1`, oldest); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{user, fresh} {
		if err := svc.RecalculatePMC(ctx, u, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := readCurve(t, pool, user), readCurve(t, pool, fresh); got != want {
		t.Errorf("curve = %+v, want that of an account that never had the activity: %+v", got, want)
	}
}

func TestRecalculatePMCClearsCurveWithoutActivities(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	svc := &Service{DB: &database.DB{Pool: pool}}
	user, other := insertCurveUser(t, pool), insertCurveUser(t, pool)

	only := insertCurveActivity(t, pool, user, 5, 80)
	insertCurveActivity(t, pool, other, 5, 80)
	for _, u := range []string{user, other} {
		if err := svc.RecalculatePMC(ctx, u, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `DELETE FROM activities WHERE id = $1`, only); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecalculatePMC(ctx, user, time.Time{}); err != nil {
		t.Fatal(err)
	}
	var left, otherLeft int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE user_id = $1), count(*) FILTER (WHERE user_id = $2)
		FROM pmc_daily`, user, other).Scan(&left, &otherLeft); err != nil {
		t.Fatal(err)
	}
	if left != 0 || otherLeft == 0 {
		t.Errorf("curve rows = %d (other account %d), want none and the other account's kept", left, otherLeft)
	}
}

// A read that fails says nothing about the activities: the stored curve stays
// and the caller learns of the error.
func TestRecalculatePMCKeepsCurveWhenReadFails(t *testing.T) {
	pool := testdb.Open(t)
	user := insertCurveUser(t, pool)
	insertCurveActivity(t, pool, user, 5, 80)
	for name, statement := range map[string]string{
		"first activity": "MIN(started_at)",
		"daily load":     "SUM(a.computed_tss)",
	} {
		t.Run(name, func(t *testing.T) {
			if err := (&Service{DB: &database.DB{Pool: pool}}).RecalculatePMC(t.Context(), user, time.Time{}); err != nil {
				t.Fatal(err)
			}
			want := readCurve(t, pool, user)
			if want.load != 80 {
				t.Fatalf("load before = %.0f, want 80", want.load)
			}
			svc := &Service{DB: &database.DB{Pool: testdb.OpenFailing(t, statement)}}
			if err := svc.RecalculatePMC(t.Context(), user, time.Time{}); !errors.Is(err, context.Canceled) {
				t.Errorf("error = %v, want that of the failed read", err)
			}
			if got := readCurve(t, pool, user); got != want {
				t.Errorf("curve = %+v, want it unchanged: %+v", got, want)
			}
		})
	}
}

// insertPowerRide adds an hour at 240 W with a stored load.
func insertPowerRide(t *testing.T, pool *pgxpool.Pool, user string, subSport int, load float64) string {
	t.Helper()
	id := insertCurveActivity(t, pool, user, 5, load)
	if _, err := pool.Exec(t.Context(), `
		UPDATE activities SET fit_sport_id = 2, fit_sub_sport_id = $2, moving_time_s = 3600, avg_power_w = 240 WHERE id = $1`,
		id, subSport); err != nil {
		t.Fatal(err)
	}
	return id
}

// insertThresholds gives the user a threshold of 300 W for cycling and another
// one in the profile.
func insertThresholds(t *testing.T, pool *pgxpool.Pool, user string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO training_zones (user_id, sport, sub_sport, zone_type, functional_threshold_power)
		VALUES ($1, 2, 0, 'power', 300)`, user); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE users SET ftp_w = 250, max_hr_bpm = 185 WHERE id = $1`, user); err != nil {
		t.Fatal(err)
	}
}

func readLoad(t *testing.T, pool *pgxpool.Pool, id string) (load float64, published bool) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `
		SELECT computed_tss, NOT 'load' = ANY(rule_unavailable_sources) FROM activities WHERE id = $1`, id).Scan(&load, &published); err != nil {
		t.Fatal(err)
	}
	return load, published
}

func queuedLoads(t *testing.T, pool *pgxpool.Pool, user string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		SELECT activity_id::text FROM activity_derived_recompute_queue WHERE user_id = $1 AND recompute_derived ORDER BY 1`, user)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// The thresholds have fallbacks for values that are not set. A read that fails
// must not lead to them, and the stored load must go on counting.
func TestComputeStoredTSSKeepsLoadWhenReadFails(t *testing.T) {
	pool := testdb.Open(t)
	user := insertCurveUser(t, pool)
	insertThresholds(t, pool, user)
	for name, c := range map[string]struct {
		subSport  int
		statement string
	}{
		"zones of the sub-sport": {7, "FROM training_zones"},
		"zones of the sport":     {0, "FROM training_zones"},
		"day":                    {7, "FROM public.health_daily_summary"},
		"profile":                {7, "ftp_w, lthr_bpm"},
		"session values":         {7, "avg_power_w, avg_heart_rate, distance_m, started_at"},
		"stream sources":         {7, "a.id = ANY($1::uuid[])"},
		"stream points":          {7, "FROM activity_streams"},
	} {
		t.Run(name, func(t *testing.T) {
			id := insertPowerRide(t, pool, user, c.subSport, 1)
			if err := (&Service{DB: &database.DB{Pool: pool}}).ComputeStoredTSS(t.Context(), user, id); err != nil {
				t.Fatal(err)
			}
			want, _ := readLoad(t, pool, id)
			if want < 63 || want > 65 {
				t.Fatalf("load = %.1f, want about 64 for an hour at 80 %% of the threshold", want)
			}
			failing := &Service{DB: &database.DB{Pool: testdb.OpenFailing(t, c.statement)}}
			if err := failing.ComputeStoredTSS(t.Context(), user, id); !errors.Is(err, context.Canceled) {
				t.Errorf("error = %v, want that of the failed read", err)
			}
			if got, published := readLoad(t, pool, id); got != want || !published {
				t.Errorf("load = %.1f, published = %v; want it unchanged: %.1f", got, published, want)
			}
		})
	}
}

// The recompute of all activities has no second run. What it could not compute
// stays in the curve with its old load and is queued.
func TestRecomputeAllTSSQueuesFailedLoads(t *testing.T) {
	pool := testdb.Open(t)
	user := insertCurveUser(t, pool)
	insertThresholds(t, pool, user)
	want := []string{insertPowerRide(t, pool, user, 0, 40), insertPowerRide(t, pool, user, 7, 50)}
	slices.Sort(want)
	importing := insertPowerRide(t, pool, user, 0, 30)
	if _, err := pool.Exec(t.Context(), `UPDATE activities SET import_pending_hash = 'pending' WHERE id = $1`, importing); err != nil {
		t.Fatal(err)
	}

	failing := &Service{DB: &database.DB{Pool: testdb.OpenFailing(t, "FROM training_zones")}}
	if err := failing.RecomputeAllTSS(t.Context(), user); err == nil {
		t.Error("the run reported no failure")
	}
	if got := queuedLoads(t, pool, user); !slices.Equal(got, want) {
		t.Errorf("queued = %v, want the failed activities without the one being imported: %v", got, want)
	}
	if got := readCurve(t, pool, user); got.load != 90 {
		t.Errorf("load of the curve = %.0f, want the stored 90", got.load)
	}
}

// cancelAt ends the caller's context when a statement with the text starts.
type cancelAt struct {
	text   string
	cancel context.CancelFunc
}

func (c cancelAt) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, c.text) {
		c.cancel()
	}
	return ctx
}

func (cancelAt) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestRecomputeAllTSSQueuesTheRestWhenStopped(t *testing.T) {
	pool := testdb.Open(t)
	user := insertCurveUser(t, pool)
	insertThresholds(t, pool, user)
	want := []string{insertPowerRide(t, pool, user, 0, 40), insertPowerRide(t, pool, user, 0, 50)}
	slices.Sort(want)

	ctx, cancel := context.WithCancel(t.Context())
	cfg := pool.Config()
	cfg.ConnConfig.Tracer = cancelAt{"FROM training_zones", cancel}
	stopping, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stopping.Close)
	if err := (&Service{DB: &database.DB{Pool: stopping}}).RecomputeAllTSS(ctx, user); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want that the run was stopped", err)
	}
	if got := queuedLoads(t, pool, user); !slices.Equal(got, want) {
		t.Errorf("queued = %v, want all that were not reached: %v", got, want)
	}
}

// A failure outside the single activities is repeated as well.
func TestRecomputeAllTSSQueuesAfterFailedListOrCurve(t *testing.T) {
	pool := testdb.Open(t)
	for name, c := range map[string]struct {
		statement string
		queued    int
	}{
		"list":  {"ORDER BY started_at DESC", 2},
		"curve": {"SUM(a.computed_tss)", 1},
	} {
		t.Run(name, func(t *testing.T) {
			user := insertCurveUser(t, pool)
			ready := insertPowerRide(t, pool, user, 0, 40)
			importing := insertPowerRide(t, pool, user, 0, 50)
			if _, err := pool.Exec(t.Context(), `UPDATE activities SET import_pending_hash = 'pending', started_at = now() WHERE id = $1`, importing); err != nil {
				t.Fatal(err)
			}
			failing := &Service{DB: &database.DB{Pool: testdb.OpenFailing(t, c.statement)}}
			if err := failing.RecomputeAllTSS(t.Context(), user); !errors.Is(err, context.Canceled) {
				t.Errorf("error = %v, want that of the failed read", err)
			}
			if got := queuedLoads(t, pool, user); len(got) != c.queued || !slices.Contains(got, ready) {
				t.Errorf("queued = %v, want %d activities with %s, which can be computed", got, c.queued, ready)
			}
		})
	}
}

// The import of a multisport activity can take long or stop halfway. A part
// that is complete gets its load; one that is gone needs none.
func TestRecomputeAllTSSComputesFinishedPartOfAnImport(t *testing.T) {
	pool := testdb.Open(t)
	user := insertCurveUser(t, pool)
	insertThresholds(t, pool, user)
	parent, part := insertPowerRide(t, pool, user, 0, 1), insertPowerRide(t, pool, user, 0, 1)
	if _, err := pool.Exec(t.Context(), `UPDATE activities SET import_pending_hash = 'pending' WHERE id = $1`, parent); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE activities SET parent_id = $2 WHERE id = $1`, part, parent); err != nil {
		t.Fatal(err)
	}
	svc := &Service{DB: &database.DB{Pool: pool}}
	if err := svc.RecomputeAllTSS(t.Context(), user); !errors.Is(err, errInputsPending) {
		t.Errorf("error = %v, want that the parent is being imported", err)
	}
	if got, published := readLoad(t, pool, part); got < 63 || got > 65 || !published {
		t.Errorf("load of the part = %.1f, published = %v; want about 64", got, published)
	}
	if stored, err := svc.recomputeStoredTSS(t.Context(), user, "00000000-0000-4000-8000-000000000000"); stored || err != nil {
		t.Errorf("deleted activity: stored = %v, err = %v; want neither", stored, err)
	}
}
