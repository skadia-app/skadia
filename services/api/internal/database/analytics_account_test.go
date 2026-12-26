package database

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

type analyticsReadTrace struct {
	mu          sync.Mutex
	begins      []string
	cancelAt    string
	cancel      context.CancelFunc
	onQueryOnce string
	onQueryFn   func()
}

func (tr *analyticsReadTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tr.mu.Lock()
	if strings.HasPrefix(data.SQL, "begin") {
		tr.begins = append(tr.begins, data.SQL)
	}
	if tr.cancel != nil && tr.cancelAt != "" && strings.Contains(data.SQL, tr.cancelAt) {
		tr.cancel()
	}
	var hook func()
	if tr.onQueryFn != nil && tr.onQueryOnce != "" && strings.Contains(data.SQL, tr.onQueryOnce) {
		hook = tr.onQueryFn
		tr.onQueryFn = nil
	}
	tr.mu.Unlock()
	if hook != nil {
		hook()
	}
	return ctx
}

func (*analyticsReadTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (tr *analyticsReadTrace) reset() {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.begins = nil
	tr.cancelAt = ""
	tr.cancel = nil
	tr.onQueryOnce = ""
	tr.onQueryFn = nil
}

func (tr *analyticsReadTrace) assertSingleRRO(t *testing.T, op string) {
	t.Helper()
	tr.mu.Lock()
	begins := append([]string(nil), tr.begins...)
	tr.mu.Unlock()
	if len(begins) != 1 || begins[0] != "begin isolation level repeatable read read only" {
		t.Fatalf("%s: tx begins = %v, want single repeatable read read only tx", op, begins)
	}
}

func newRestrictedAnalyticsPool(t *testing.T, admin *pgxpool.Pool) (*DB, *analyticsReadTrace, string, string) {
	t.Helper()
	cfg := admin.Config()
	cfg.MaxConns = 1
	tr := &analyticsReadTrace{}
	cfg.ConnConfig.Tracer = tr
	requestRole := dbrole.ForDatabase(dbrole.Request, cfg.ConnConfig.Database)
	readonlyRole := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{readonlyRole}.Sanitize())
		return err
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &DB{Pool: pool}, tr, requestRole, readonlyRole
}

func assertAnalyticsPoolIdle(t *testing.T, pool *pgxpool.Pool, wantRole string) {
	t.Helper()
	var role, account string
	if err := pool.QueryRow(t.Context(), `
		SELECT current_user, COALESCE(current_setting('app.current_user_id', true), '')`).Scan(&role, &account); err != nil {
		t.Fatal(err)
	}
	if role != wantRole || account != "" {
		t.Fatalf("pool not clean after read: role=%q want=%q bound=%t", role, wantRole, account != "")
	}
}

func TestTrainingAnalyticsReadsBindToAccountSnapshot(t *testing.T) {
	admin := testdb.Open(t)
	db, tr, requestRole, readonlyRole := newRestrictedAnalyticsPool(t, admin)

	acctA, acctB, acctEmpty := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, uid := range []string{acctA, acctB, acctEmpty} {
		if _, err := admin.Exec(t.Context(), `
			INSERT INTO users (id, username, registration_source)
			VALUES ($1, $1::uuid::text, 'test')`, uid); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := admin.Exec(ctx, `DELETE FROM users WHERE id = $1`, uid); err != nil {
				t.Errorf("cleanup user %s: %v", uid, err)
			}
		})
	}

	now := time.Now().UTC().Truncate(24 * time.Hour)
	dayA := now.AddDate(0, 0, -10)
	dayB := now.AddDate(0, 0, -5)

	insertActivity := func(userID, sport string, at time.Time, distM, elevM, speedMS float64, powerW int, movingS int, excluded bool) string {
		t.Helper()
		id := uuid.NewString()
		if _, err := admin.Exec(t.Context(), `
			INSERT INTO activities (
				id, user_id, sport_type, started_at, ended_at,
				distance_m, elevation_gain_m, avg_speed_ms, avg_power_w,
				moving_time_s, elapsed_time_s, exclude_from_stats
			) VALUES ($1,$2,$3,$4,$4::timestamptz + INTERVAL '1 hour',$5,$6,$7,$8,$9,$9,$10)`,
			id, userID, sport, at, distM, elevM, speedMS, powerW, movingS, excluded); err != nil {
			t.Fatal(err)
		}
		return id
	}

	actA := insertActivity(acctA, "running", dayA, 12000, 320, 3.8, 260, 3150, false)
	blockedA := insertActivity(acctA, "running", dayA.Add(2*time.Hour), 50000, 900, 5.0, 420, 10000, false)
	insertActivity(acctA, "running", dayA.Add(3*time.Hour), 99000, 1500, 6.0, 500, 15000, true) // excluded
	actB := insertActivity(acctB, "cycling", dayB, 42000, 650, 8.5, 310, 4900, false)

	if _, err := admin.Exec(t.Context(), `
		INSERT INTO activity_time_in_zone (activity_id, zone_type, zone_index, seconds)
		VALUES ($1, 'hr', 2, 1200), ($2, 'hr', 2, 9999), ($3, 'hr', 3, 2400)`,
		actA, blockedA, actB); err != nil {
		t.Fatal(err)
	}

	policy := pgx.Identifier{"analytics_training_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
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
			t.Errorf("drop test policy: %v", err)
		}
	})

	fromDate := now.AddDate(0, 0, -20)
	toDate := now

	t.Run("A/B/A isolation and single RR/RO snapshot", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			uid     string
			dist    float64
			sport   string
			zoneIdx int
			zoneSec int64
			recAct  string
		}{
			{"A-1", acctA, 12000, "running", 2, 1200, actA},
			{"B", acctB, 42000, "cycling", 3, 2400, actB},
			{"A-2", acctA, 12000, "running", 2, 1200, actA},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tr.reset()
				yp, err := db.GetYearProgression(t.Context(), tc.uid, "distance_m", OutingFilter{})
				if err != nil || len(yp) != 1 || yp[0].Value != tc.dist {
					t.Fatalf("GetYearProgression = %+v (%v), want 1 row with %v", yp, err, tc.dist)
				}
				tr.assertSingleRRO(t, "GetYearProgression")
				assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)

				tr.reset()
				ypr, err := db.GetYearProgressionRolling(t.Context(), tc.uid, "distance_m", 30, "day", OutingFilter{}, fromDate, toDate)
				if err != nil || len(ypr) == 0 || ypr[len(ypr)-1].Value != tc.dist {
					t.Fatalf("GetYearProgressionRolling last = %+v (%v), want %v", ypr, err, tc.dist)
				}
				tr.assertSingleRRO(t, "GetYearProgressionRolling")
				assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)

				tr.reset()
				tv, err := db.GetTrainingVolume(t.Context(), tc.uid, "year", "distance_m", OutingFilter{})
				if err != nil || len(tv) != 1 || tv[0].Total != tc.dist || tv[0].BySport[tc.sport] != tc.dist || len(tv[0].BySport) != 1 {
					t.Fatalf("GetTrainingVolume = %+v (%v), want total=%v sport=%s", tv, err, tc.dist, tc.sport)
				}
				tr.assertSingleRRO(t, "GetTrainingVolume")
				assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)

				tr.reset()
				zd, err := db.GetZoneDistribution(t.Context(), tc.uid, "hr", "year", OutingFilter{})
				if err != nil || len(zd) != 1 || zd[0].ZoneIndex != tc.zoneIdx || zd[0].TotalSeconds != tc.zoneSec {
					t.Fatalf("GetZoneDistribution = %+v (%v), want zone=%d sec=%d", zd, err, tc.zoneIdx, tc.zoneSec)
				}
				tr.assertSingleRRO(t, "GetZoneDistribution")
				assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)

				tr.reset()
				pr, err := db.GetPersonalRecords(t.Context(), tc.uid)
				if err != nil || len(pr) != 4 || pr[0].ActivityID != tc.recAct || pr[0].Value != tc.dist {
					t.Fatalf("GetPersonalRecords = %+v (%v), want 4 records with max_distance=%v (%s)", pr, err, tc.dist, tc.recAct)
				}
				tr.assertSingleRRO(t, "GetPersonalRecords")
				assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)
			})
		}
	})

	t.Run("empty account returns non-nil empty slices", func(t *testing.T) {
		if yp, err := db.GetYearProgression(t.Context(), acctEmpty, "distance_m", OutingFilter{}); err != nil || yp == nil || len(yp) != 0 {
			t.Fatalf("empty GetYearProgression = %#v (%v)", yp, err)
		}
		if tv, err := db.GetTrainingVolume(t.Context(), acctEmpty, "year", "distance_m", OutingFilter{}); err != nil || tv == nil || len(tv) != 0 {
			t.Fatalf("empty GetTrainingVolume = %#v (%v)", tv, err)
		}
		if zd, err := db.GetZoneDistribution(t.Context(), acctEmpty, "hr", "year", OutingFilter{}); err != nil || zd == nil || len(zd) != 0 {
			t.Fatalf("empty GetZoneDistribution = %#v (%v)", zd, err)
		}
		if pr, err := db.GetPersonalRecords(t.Context(), acctEmpty); err != nil || pr == nil || len(pr) != 0 {
			t.Fatalf("empty GetPersonalRecords = %#v (%v)", pr, err)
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

		if rows, err := db.GetYearProgression(t.Context(), acctA, "distance_m", OutingFilter{}); err == nil || rows != nil {
			t.Fatalf("GetYearProgression masked SQL error: rows=%v err=%v", rows, err)
		}
		if rows, err := db.GetYearProgressionRolling(t.Context(), acctA, "distance_m", 30, "day", OutingFilter{}, fromDate, toDate); err == nil || rows != nil {
			t.Fatalf("GetYearProgressionRolling masked SQL error: rows=%v err=%v", rows, err)
		}
		if rows, err := db.GetTrainingVolume(t.Context(), acctA, "year", "distance_m", OutingFilter{}); err == nil || rows != nil {
			t.Fatalf("GetTrainingVolume masked SQL error: rows=%v err=%v", rows, err)
		}
		if rows, err := db.GetZoneDistribution(t.Context(), acctA, "hr", "year", OutingFilter{}); err == nil || rows != nil {
			t.Fatalf("GetZoneDistribution masked SQL error: rows=%v err=%v", rows, err)
		}
		if rows, err := db.GetPersonalRecords(t.Context(), acctA); err == nil || rows != nil {
			t.Fatalf("GetPersonalRecords masked SQL error: rows=%v err=%v", rows, err)
		}
		assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)

		// Next account still works cleanly on the reused connection.
		if pr, err := db.GetPersonalRecords(t.Context(), acctB); err != nil || len(pr) != 4 || pr[0].ActivityID != actB {
			t.Fatalf("account B after A error = %+v (%v)", pr, err)
		}
		assertAnalyticsPoolIdle(t, db.Pool, readonlyRole)
	})

	t.Run("invalid account IDs and denied role switch fail closed", func(t *testing.T) {
		for _, invalid := range []string{"", uuid.Nil.String(), "not-a-uuid"} {
			if _, err := db.GetYearProgression(t.Context(), invalid, "distance_m", OutingFilter{}); err == nil {
				t.Fatalf("GetYearProgression accepted %q", invalid)
			}
			if _, err := db.GetPersonalRecords(t.Context(), invalid); err == nil {
				t.Fatalf("GetPersonalRecords accepted %q", invalid)
			}
		}
		denied := &DB{Pool: testdb.OpenReadonly(t)}
		if _, err := denied.GetYearProgression(t.Context(), acctA, "distance_m", OutingFilter{}); err == nil {
			t.Fatal("GetYearProgression succeeded without request role switch")
		}
		if _, err := denied.GetYearProgressionRolling(t.Context(), acctA, "distance_m", 30, "day", OutingFilter{}, fromDate, toDate); err == nil {
			t.Fatal("GetYearProgressionRolling succeeded without request role switch")
		}
		if _, err := denied.GetTrainingVolume(t.Context(), acctA, "year", "distance_m", OutingFilter{}); err == nil {
			t.Fatal("GetTrainingVolume succeeded without request role switch")
		}
		if _, err := denied.GetZoneDistribution(t.Context(), acctA, "hr", "year", OutingFilter{}); err == nil {
			t.Fatal("GetZoneDistribution succeeded without request role switch")
		}
		if _, err := denied.GetPersonalRecords(t.Context(), acctA); err == nil {
			t.Fatal("GetPersonalRecords succeeded without request role switch")
		}
	})
}
