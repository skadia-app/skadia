package pmc

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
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
