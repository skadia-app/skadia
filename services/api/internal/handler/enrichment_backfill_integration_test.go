package handler

// Integration test for GeocodingBackfill idempotency (#30).
//
// Uses the per-user unique partial index idx_bg_jobs_one_running to verify
// that a second concurrent call for the same (user, job_type) is rejected at
// the DB layer.  Requires TEST_DATABASE_URL to be set.

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func backfillTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := testdb.RequireSafeDSN(t)
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect to test DB: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func backfillTestUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	userID := uuid.New().String()
	_, err := pool.Exec(context.Background(),
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID,
		"backfill_test_"+userID[:8],
		"backfill_test_"+userID[:8]+"@example.com",
	)
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM background_jobs WHERE user_id = $1", userID) //nolint:errcheck
		pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", userID)                //nolint:errcheck
	})
	return userID
}

// TestGeocodingBackfill_IdempotencyGuard verifies that a second
// InsertBackgroundJobGuarded call for the same (user, 'geocoding_backfill')
// returns inserted=false when the first is still running (#30).
func TestGeocodingBackfill_IdempotencyGuard(t *testing.T) {
	pool := backfillTestPool(t)
	db := &database.DB{Pool: pool}
	userID := backfillTestUser(t, pool)
	ctx := context.Background()

	firstID, firstInserted, err := db.InsertBackgroundJobGuarded(
		ctx, userID, "geocoding_backfill", nil, nil, 100)
	if err != nil {
		t.Fatalf("first insert: %v", err)
	}
	if !firstInserted {
		t.Fatal("first InsertBackgroundJobGuarded should have inserted")
	}
	if firstID == "" {
		t.Fatal("first job ID is empty")
	}

	// Second call must be rejected because the first is still 'running'.
	secondID, secondInserted, err := db.InsertBackgroundJobGuarded(
		ctx, userID, "geocoding_backfill", nil, nil, 100)
	if err != nil {
		t.Fatalf("second insert: %v", err)
	}
	if secondInserted {
		t.Error("second InsertBackgroundJobGuarded should have been blocked by partial unique index")
	}
	if secondID != "" {
		t.Errorf("second job ID should be empty when blocked, got %q", secondID)
	}

	// After completing the first job, a new insert must succeed.
	if err := db.CompleteBackgroundJob(ctx, firstID, false, ""); err != nil {
		t.Fatalf("complete first job: %v", err)
	}
	thirdID, thirdInserted, err := db.InsertBackgroundJobGuarded(
		ctx, userID, "geocoding_backfill", nil, nil, 100)
	if err != nil {
		t.Fatalf("third insert: %v", err)
	}
	if !thirdInserted {
		t.Error("third InsertBackgroundJobGuarded should succeed after first completed")
	}
	if thirdID == "" {
		t.Error("third job ID is empty")
	}
}

type locationWeatherProbe struct {
	calls int
	lat   float64
	err   error
}

func (p *locationWeatherProbe) FetchReadings(_ context.Context, reqs []enrichment.WeatherRequest) ([]model.WeatherReading, error) {
	p.calls++
	p.lat = reqs[0].Lat
	if p.err != nil {
		return nil, p.err
	}
	return []model.WeatherReading{{ReadingType: "single", RecordedAt: reqs[0].At, TempC: new(12.0), Tags: []string{"regen"}}}, nil
}

func TestLocationWeatherBackfillRechecksInputsAndRetries(t *testing.T) {
	ctx := t.Context()
	pool := backfillTestPool(t)
	user := backfillTestUser(t, pool)
	probe := &locationWeatherProbe{}
	h := &Handler{DB: &database.DB{Pool: pool}, Stage1Deps: &enrichment.Stage1Deps{Weather: probe}}
	id, tag := uuid.NewString(), uuid.NewString()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO activities(id,user_id,sport_type,started_at,has_gps,is_virtual) VALUES ($1,$2,'cycling',now(),false,false)", id, user)
	exec("INSERT INTO tags(id,user_id,name,lat,lng) VALUES ($1,$2,'Studio',20,10)", tag, user)
	exec("INSERT INTO tags(user_id,name,is_system,category,system_code) VALUES($1,'Regen',true,'weather','weather_rain') ON CONFLICT (user_id,name) DO UPDATE SET category='weather',is_system=true,system_code='weather_rain'", user)
	exec("INSERT INTO activity_tags(activity_id,tag_id) VALUES($1,$2)", id, tag)
	run := func(force bool) error {
		return h.runLocationBackfill(ctx, user, tag, []string{id}, force, nil)
	}
	if err := run(false); err != nil || probe.calls != 1 || probe.lat != 20 {
		t.Fatalf("first run %+v err=%v", probe, err)
	}
	exec("UPDATE tags SET lat=21 WHERE id=$1", tag)
	probe.err = errors.New("unavailable")
	if err := run(true); !errors.Is(err, probe.err) {
		t.Fatalf("fetch error not reported: %v", err)
	}
	check := func(wantBlocked, wantTag bool) {
		t.Helper()
		var blocked, linked bool
		var readings int
		if err := pool.QueryRow(ctx, `
            SELECT 'weather'=ANY(a.rule_unavailable_sources),
                EXISTS(SELECT FROM activity_tags atg JOIN tags t ON t.id=atg.tag_id WHERE atg.activity_id=a.id AND t.name='Regen'),
                (SELECT count(*) FROM activity_weather WHERE activity_id=a.id)
            FROM activities a WHERE a.id=$1`, id).Scan(&blocked, &linked, &readings); err != nil || blocked != wantBlocked || linked != wantTag || readings != 1 {
			t.Fatalf("blocked=%v linked=%v readings=%d err=%v", blocked, linked, readings, err)
		}
	}
	check(true, true)
	probe.err = nil
	exec("UPDATE users SET weather_auto_tags=false WHERE id=$1", user)
	if err := run(false); err != nil || probe.calls != 3 || probe.lat != 21 {
		t.Fatalf("retry %+v err=%v", probe, err)
	}
	check(false, false)
	exec("DELETE FROM activity_tags WHERE activity_id=$1 AND tag_id=$2", id, tag)
	if err := h.refreshLocationActivity(ctx, user, tag, id, true, false, nil); err != nil || probe.calls != 3 {
		t.Fatalf("removed location: %+v err=%v", probe, err)
	}
}
