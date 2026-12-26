package database

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestStatsReadsBindToAccountSnapshot(t *testing.T) {
	admin := testdb.Open(t)
	db, tr, requestRole, readonlyRole := newRestrictedAnalyticsPool(t, admin)

	acctA, acctB, acctEmpty := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, tc := range []struct {
		id, tz string
	}{
		{acctA, "Pacific/Kiritimati"},
		{acctB, "Etc/GMT+12"},
		{acctEmpty, "UTC"},
	} {
		if _, err := admin.Exec(t.Context(), `
			INSERT INTO users (id, username, registration_source, timezone)
			VALUES ($1, $1::uuid::text, 'test', $2)`, tc.id, tc.tz); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := admin.Exec(ctx, `DELETE FROM users WHERE id = $1`, tc.id); err != nil {
				t.Errorf("cleanup user %s: %v", tc.id, err)
			}
		})
	}

	dayA := time.Date(2026, 4, 10, 10, 0, 0, 0, time.UTC)
	dayB := time.Date(2026, 5, 15, 10, 0, 0, 0, time.UTC)

	insertAct := func(userID, sport string, at time.Time, tz string, distM, elevM float64, countries []string, excluded bool) string {
		t.Helper()
		id := uuid.NewString()
		if _, err := admin.Exec(t.Context(), `
			INSERT INTO activities (
				id, user_id, sport_type, started_at, ended_at, timezone,
				distance_m, elevation_gain_m, elevation_loss_m,
				moving_time_s, elapsed_time_s, visited_country_codes, exclude_from_stats
			) VALUES ($1,$2,$3,$4,$4::timestamptz + INTERVAL '1 hour',$5,$6,$7,$7,3600,3700,$8,$9)`,
			id, userID, sport, at, tz, distM, elevM, countries, excluded); err != nil {
			t.Fatal(err)
		}
		return id
	}

	actA := insertAct(acctA, "running", dayA, "UTC", 11000, 210, []string{"DE"}, false)
	blockedA := insertAct(acctA, "running", dayA.Add(24*time.Hour), "UTC", 88000, 999, []string{"FR"}, false)
	insertAct(acctA, "running", dayA.Add(48*time.Hour), "UTC", 77000, 888, []string{"IT"}, true) // excluded
	_ = actA
	_ = insertAct(acctB, "cycling", dayB, "UTC", 33000, 520, []string{"AT", "CH"}, false)

	policy := pgx.Identifier{"analytics_stats_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	rule := fmt.Sprintf(`user_id NOT IN ('%s'::uuid,'%s'::uuid,'%s'::uuid) OR (
		current_user::text = '%s'
		AND current_setting('transaction_isolation') = 'repeatable read'
		AND current_setting('transaction_read_only') = 'on'
		AND id <> '%s'::uuid
	)`, acctA, acctB, acctEmpty, requestRole, blockedA)
	if _, err := admin.Exec(t.Context(), "CREATE POLICY "+policy+" ON public.activities AS RESTRICTIVE FOR SELECT TO "+
		pgx.Identifier{requestRole}.Sanitize()+" USING ("+rule+")"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP POLICY IF EXISTS "+policy+" ON public.activities"); err != nil {
			t.Errorf("drop stats test policy: %v", err)
		}
	})

	t.Run("A/B/A isolation and single RR/RO snapshot", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			uid       string
			dist      float64
			countries int64
			sport     string
			eddKm     float64
			year      int
			month     int
			day       string
		}{
			{"A-1", acctA, 11000, 1, "running", 11, 2026, 4, "2026-04-10"},
			{"B", acctB, 33000, 2, "cycling", 33, 2026, 5, "2026-05-15"},
			{"A-2", acctA, 11000, 1, "running", 11, 2026, 4, "2026-04-10"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tr.reset()
				ls, err := db.GetLifetimeStats(t.Context(), tc.uid, OutingFilter{})
				if err != nil || ls.TotalActivities != 1 || ls.TotalDistanceM != tc.dist || ls.Countries != tc.countries || ls.ActiveDays != 1 {
					t.Fatalf("GetLifetimeStats = %+v (%v), want 1 act dist=%v countries=%d", ls, err, tc.dist, tc.countries)
				}
				tr.assertSingleRRO(t, "GetLifetimeStats")
				assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)

				tr.reset()
				edd, err := db.GetEddingtonData(t.Context(), tc.uid, "km", OutingFilter{})
				if err != nil || len(edd) != 1 || edd[0] != tc.eddKm {
					t.Fatalf("GetEddingtonData = %+v (%v), want [%v]", edd, err, tc.eddKm)
				}
				tr.assertSingleRRO(t, "GetEddingtonData")
				assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)

				for _, distType := range []string{"sport", "country", "distance_bucket"} {
					tr.reset()
					rows, err := db.GetDistribution(t.Context(), tc.uid, distType, "distance_m", OutingFilter{})
					if err != nil || len(rows) == 0 {
						t.Fatalf("GetDistribution(%s) = %+v (%v)", distType, rows, err)
					}
					if distType == "sport" && (len(rows) != 1 || rows[0].Label != tc.sport || rows[0].Value != tc.dist) {
						t.Fatalf("GetDistribution(sport) = %+v, want %s=%v", rows, tc.sport, tc.dist)
					}
					tr.assertSingleRRO(t, "GetDistribution/"+distType)
					assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)
				}

				tr.reset()
				yo, err := db.GetYearlyOverview(t.Context(), tc.uid)
				if err != nil || len(yo) != 1 || yo[0].Year != tc.year || yo[0].Month != tc.month || yo[0].DistanceM != tc.dist {
					t.Fatalf("GetYearlyOverview = %+v (%v), want %d-%d dist=%v", yo, err, tc.year, tc.month, tc.dist)
				}
				tr.assertSingleRRO(t, "GetYearlyOverview")
				assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)

				tr.reset()
				days, err := db.GetActiveDays(t.Context(), tc.uid)
				if err != nil || len(days) != 1 || days[0].Format(time.DateOnly) != tc.day {
					t.Fatalf("GetActiveDays = %+v (%v), want [%s]", days, err, tc.day)
				}
				tr.assertSingleRRO(t, "GetActiveDays")
				assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)
			})
		}
	})

	t.Run("SQL error is propagated and connection stays reusable", func(t *testing.T) {
		failRule := fmt.Sprintf(`(%s) AND CASE WHEN current_setting('app.current_user_id', true) = '%s'
			THEN (1 / CASE WHEN user_id = '%s'::uuid THEN 0 ELSE 1 END) > 0 ELSE true END`, rule, acctA, acctA)
		if _, err := admin.Exec(t.Context(), "ALTER POLICY "+policy+" ON public.activities USING ("+failRule+")"); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_, _ = admin.Exec(context.Background(), "ALTER POLICY "+policy+" ON public.activities USING ("+rule+")")
		}()

		if got, err := db.GetLifetimeStats(t.Context(), acctA, OutingFilter{}); err == nil || got != nil {
			t.Fatalf("GetLifetimeStats masked error: %+v %v", got, err)
		}
		if got, err := db.GetEddingtonData(t.Context(), acctA, "km", OutingFilter{}); err == nil || got != nil {
			t.Fatalf("GetEddingtonData masked error: %+v %v", got, err)
		}
		if got, err := db.GetDistribution(t.Context(), acctA, "sport", "count", OutingFilter{}); err == nil || got != nil {
			t.Fatalf("GetDistribution masked error: %+v %v", got, err)
		}
		if got, err := db.GetYearlyOverview(t.Context(), acctA); err == nil || got != nil {
			t.Fatalf("GetYearlyOverview masked error: %+v %v", got, err)
		}
		if got, err := db.GetActiveDays(t.Context(), acctA); err == nil || got != nil {
			t.Fatalf("GetActiveDays masked error: %+v %v", got, err)
		}
		assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)

		// Next account still works cleanly on the reused connection.
		if ls, err := db.GetLifetimeStats(t.Context(), acctB, OutingFilter{}); err != nil || ls.TotalActivities != 1 || ls.TotalDistanceM != 33000 {
			t.Fatalf("account B after A error = %+v (%v)", ls, err)
		}
		assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)
	})

	t.Run("shared snapshot across lifetime stats, countries, active days and account timezone", func(t *testing.T) {
		snapAcct := uuid.NewString()
		if _, err := admin.Exec(t.Context(), `
			INSERT INTO users (id, username, registration_source, timezone)
			VALUES ($1, $1::uuid::text, 'test', 'Pacific/Kiritimati')`, snapAcct); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := admin.Exec(ctx, `DELETE FROM users WHERE id = $1`, snapAcct); err != nil {
				t.Errorf("cleanup snapshot user: %v", err)
			}
		})
		insertAct(snapAcct, "running", dayA, "UTC", 10000, 100, []string{"DE"}, false)

		// While the lifetime-stats snapshot is between totals and countries,
		// commit a new activity (new country + new active day) and change
		// users.timezone on the admin pool. None of the later queries in the
		// same REPEATABLE READ snapshot may observe those concurrent writes.
		tr.reset()
		tr.mu.Lock()
		tr.onQueryOnce = "visited_country_codes"
		tr.onQueryFn = func() {
			insertAct(snapAcct, "running", dayA.Add(48*time.Hour), "UTC", 25000, 400, []string{"JP"}, false)
			if _, err := admin.Exec(t.Context(), `UPDATE users SET timezone = 'Etc/GMT+12' WHERE id = $1`, snapAcct); err != nil {
				t.Errorf("concurrent timezone update: %v", err)
			}
		}
		tr.mu.Unlock()

		snap, err := db.GetLifetimeStatsWithStreak(t.Context(), snapAcct, OutingFilter{})
		if err != nil {
			t.Fatalf("GetLifetimeStatsWithStreak: %v", err)
		}
		tr.assertSingleRRO(t, "GetLifetimeStatsWithStreak")
		assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)

		kiritimati := time.Now().In(time.FixedZone("", 14*3600))
		wantKiritimatiDay := time.Date(kiritimati.Year(), kiritimati.Month(), kiritimati.Day(), 0, 0, 0, 0, time.UTC)
		if snap.Stats.TotalActivities != 1 || snap.Stats.Countries != 1 || len(snap.ActiveDays) != 1 || !snap.Today.Equal(wantKiritimatiDay) {
			t.Fatalf("torn snapshot observed concurrent writes: stats=%+v days=%v today=%s wantToday=%s",
				snap.Stats, snap.ActiveDays, snap.Today.Format(time.DateOnly), wantKiritimatiDay.Format(time.DateOnly))
		}

		// Subsequent snapshot sees both committed changes cleanly.
		tr.reset()
		streakSnap, err := db.GetStreakSnapshot(t.Context(), snapAcct)
		if err != nil {
			t.Fatalf("GetStreakSnapshot: %v", err)
		}
		tr.assertSingleRRO(t, "GetStreakSnapshot")
		assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)

		baker := time.Now().In(time.FixedZone("", -12*3600))
		wantBakerDay := time.Date(baker.Year(), baker.Month(), baker.Day(), 0, 0, 0, 0, time.UTC)
		if len(streakSnap.ActiveDays) != 2 || !streakSnap.Today.Equal(wantBakerDay) {
			t.Fatalf("post-commit GetStreakSnapshot = days:%v today:%s, want 2 days and %s",
				streakSnap.ActiveDays, streakSnap.Today.Format(time.DateOnly), wantBakerDay.Format(time.DateOnly))
		}
	})

	t.Run("unknown stored activity timezone recovers via savepoint in the same snapshot", func(t *testing.T) {
		tzAcct := uuid.NewString()
		if _, err := admin.Exec(t.Context(), `
			INSERT INTO users (id, username, registration_source, timezone)
			VALUES ($1, $1::uuid::text, 'test', 'UTC')`, tzAcct); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := admin.Exec(ctx, `DELETE FROM users WHERE id = $1`, tzAcct); err != nil {
				t.Errorf("cleanup unknown-tz user: %v", err)
			}
		})
		insertAct(tzAcct, "running", dayA, "Mars/Olympus", 15000, 300, []string{"DE"}, false)

		tr.reset()
		snap, err := db.GetLifetimeStatsWithStreak(t.Context(), tzAcct, OutingFilter{})
		if err != nil || snap.Stats.TotalActivities != 1 || snap.Stats.ActiveDays != 1 || len(snap.ActiveDays) != 1 {
			t.Fatalf("unknown timezone lifetime stats = %+v (%v)", snap, err)
		}
		tr.assertSingleRRO(t, "GetLifetimeStatsWithStreak/unknown-tz")
		assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)

		tr.reset()
		edd, err := db.GetEddingtonData(t.Context(), tzAcct, "km", OutingFilter{})
		if err != nil || len(edd) != 1 || edd[0] != 15 {
			t.Fatalf("unknown timezone eddington = %+v (%v)", edd, err)
		}
		tr.assertSingleRRO(t, "GetEddingtonData/unknown-tz")
		assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)
	})

	t.Run("filters using tags and gear assignments work under request role", func(t *testing.T) {
		tagID := uuid.New()
		gearID := uuid.New()
		if _, err := admin.Exec(t.Context(), `INSERT INTO tags (id, user_id, name, color) VALUES ($1, $2, 'SyntheticTag', '#112233')`, tagID, acctA); err != nil {
			t.Fatal(err)
		}
		if _, err := admin.Exec(t.Context(), `INSERT INTO activity_tags (activity_id, tag_id) VALUES ($1, $2)`, actA, tagID); err != nil {
			t.Fatal(err)
		}
		if _, err := admin.Exec(t.Context(), `INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, 'SyntheticShoe', 'shoes', 'shoes')`, gearID, acctA); err != nil {
			t.Fatal(err)
		}
		if _, err := admin.Exec(t.Context(), `INSERT INTO activity_gear_assignments (activity_id, gear_id, user_id, role_key) VALUES ($1, $2, $3, 'primary')`, actA, gearID, acctA); err != nil {
			t.Fatal(err)
		}

		var filter OutingFilter
		filter.AnyTag([]uuid.UUID{tagID})
		filter.Gear([]uuid.UUID{gearID})
		filter.Countries([]string{"DE"})
		commute := false
		filter.Commute(&commute)

		tr.reset()
		ls, err := db.GetLifetimeStats(t.Context(), acctA, filter)
		if err != nil || ls.TotalActivities != 1 || ls.TotalDistanceM != 11000 {
			t.Fatalf("filtered GetLifetimeStats = %+v (%v)", ls, err)
		}
		tr.assertSingleRRO(t, "GetLifetimeStats/filtered")
		assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)

		// Gear-name distribution intentionally stays outside the request role.
		gearRows, err := (&DB{Pool: admin}).GetDistribution(t.Context(), acctA, "gear", "count", OutingFilter{})
		if err != nil || len(gearRows) == 0 {
			t.Fatalf("pool gear distribution = %+v (%v)", gearRows, err)
		}
	})

	t.Run("warm custom users RLS fails closed instead of falling back to UTC", func(t *testing.T) {
		if _, err := admin.Exec(t.Context(), `ALTER TABLE public.users ENABLE ROW LEVEL SECURITY`); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := admin.Exec(context.Background(), `ALTER TABLE public.users DISABLE ROW LEVEL SECURITY`); err != nil {
				t.Errorf("restore users RLS: %v", err)
			}
		}()

		if snap, err := db.GetLifetimeStatsWithStreak(t.Context(), acctA, OutingFilter{}); err == nil || snap != nil {
			t.Fatalf("GetLifetimeStatsWithStreak bypassed warm users RLS: snap=%+v err=%v", snap, err)
		}
		if snap, err := db.GetStreakSnapshot(t.Context(), acctA); err == nil || snap != nil {
			t.Fatalf("GetStreakSnapshot bypassed warm users RLS: snap=%+v err=%v", snap, err)
		}
		assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)
	})

	t.Run("denied role switch fails closed on all bound stats readers", func(t *testing.T) {
		denied := &DB{Pool: testdb.OpenReadonly(t)}
		if _, err := denied.GetLifetimeStats(t.Context(), acctA, OutingFilter{}); err == nil {
			t.Fatal("GetLifetimeStats succeeded without request role switch")
		}
		if _, err := denied.GetLifetimeStatsWithStreak(t.Context(), acctA, OutingFilter{}); err == nil {
			t.Fatal("GetLifetimeStatsWithStreak succeeded without request role switch")
		}
		if _, err := denied.GetStreakSnapshot(t.Context(), acctA); err == nil {
			t.Fatal("GetStreakSnapshot succeeded without request role switch")
		}
		if _, err := denied.GetEddingtonData(t.Context(), acctA, "km", OutingFilter{}); err == nil {
			t.Fatal("GetEddingtonData succeeded without request role switch")
		}
		if _, err := denied.GetDistribution(t.Context(), acctA, "sport", "count", OutingFilter{}); err == nil {
			t.Fatal("GetDistribution(sport) succeeded without request role switch")
		}
		if _, err := denied.GetYearlyOverview(t.Context(), acctA); err == nil {
			t.Fatal("GetYearlyOverview succeeded without request role switch")
		}
		if _, err := denied.GetActiveDays(t.Context(), acctA); err == nil {
			t.Fatal("GetActiveDays succeeded without request role switch")
		}
	})
}
