package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

type statsWebFixture struct {
	admin, reader *pgxpool.Pool
	router        http.Handler
	requestRole   string
	readonlyRole  string
	passwordHash  string
	pid           int32
}

type statsWebAccount struct {
	id, token string
}

const statsWebPassword = "synthetic analytics stats sign-in fixture"

func statsWebRouter(t *testing.T, admin, reader *pgxpool.Pool) http.Handler {
	t.Helper()
	loginDB := &database.DB{Pool: admin}
	cfg := &config.Config{
		JWTSecret:      strings.Repeat("cd", 32),
		JWTSecretBytes: []byte(strings.Repeat("c", 32)),
		AppURL:         "https://skadia.test",
	}
	st := settings.NewStoreForTest(map[string]string{
		"app.url":               cfg.AppURL,
		"auth.api_keys_enabled": "true",
	})
	limiter := middleware.NewRateLimiter(t.Context())
	login := auth.NewHandler(loginDB, cfg, st, &auth.Mailer{}, limiter, t.Context())
	// Login and API-key revalidation use the admin fixture pool; analytics
	// statistics handlers read exclusively through the restricted reader pool.
	return buildRouter(cfg, loginDB, st, limiter, login,
		&handler.Handler{DB: loginDB, Settings: st},
		analyticshandler.NewHandler(&database.DB{Pool: reader}, nil), t.Context())
}

func newStatsWebFixture(t *testing.T) *statsWebFixture {
	t.Helper()
	admin := testdb.Open(t)
	cfg := admin.Config()
	cfg.MaxConns = 1
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = make(map[string]string)
	}
	cfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
	f := &statsWebFixture{
		admin:        admin,
		requestRole:  dbrole.ForDatabase(dbrole.Request, cfg.ConnConfig.Database),
		readonlyRole: dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database),
	}
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{f.readonlyRole}.Sanitize())
		return err
	}
	var err error
	f.reader, err = pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.reader.Close)
	f.pid = f.idle(t, f.reader, 0)
	f.passwordHash, err = argon2id.CreateHash(statsWebPassword, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	f.router = statsWebRouter(t, admin, f.reader)
	return f
}

func (f *statsWebFixture) idle(t *testing.T, pool *pgxpool.Pool, wantPID int32) int32 {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var session, role, account string
	var pid int32
	if err := conn.QueryRow(ctx, `
		SELECT session_user, current_user,
		       COALESCE(current_setting('app.current_user_id', true), ''), pg_backend_pid()`).
		Scan(&session, &role, &account, &pid); err != nil {
		t.Fatal(err)
	}
	if session != pool.Config().ConnConfig.User || role != f.readonlyRole || account != "" ||
		conn.Conn().PgConn().TxStatus() != 'I' || (wantPID != 0 && pid != wantPID) {
		t.Fatalf("stats pool connection not clean/reused: session=%q role=%q bound=%t pid=%d wantPID=%d tx=%c",
			session, role, account != "", pid, wantPID, conn.Conn().PgConn().TxStatus())
	}
	return pid
}

func (f *statsWebFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := f.admin.Exec(ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func statsWebRequest(t *testing.T, router http.Handler, method, path, token, key string, payload any, status int) []byte {
	t.Helper()
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(body))
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)
	if res.Code != status {
		t.Fatalf("%s %s: HTTP %d, want %d; %s", method, path, res.Code, status, res.Body)
	}
	return res.Body.Bytes()
}

func (f *statsWebFixture) account(t *testing.T, tz string) statsWebAccount {
	t.Helper()
	a := statsWebAccount{id: uuid.NewString()}
	username := "test_stats_" + a.id[:8]
	email := username + "@example.test"
	f.exec(t, `INSERT INTO users (id, username, email, password_hash, registration_source, email_verified, is_active, timezone)
		VALUES ($1,$2,$3,$4,'test',true,true,$5)`, a.id, username, email, f.passwordHash, tz)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := f.admin.Exec(ctx, "DELETE FROM users WHERE id = $1", a.id); err != nil {
			t.Errorf("delete synthetic stats account: %v", err)
		}
	})
	body := statsWebRequest(t, f.router, http.MethodPost, "/api/v1/auth/login", "", "",
		map[string]string{"email": email, "password": statsWebPassword}, http.StatusOK)
	var login struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &login); err != nil || login.Token == "" {
		t.Fatal("real web login did not return a session")
	}
	a.token = login.Token
	return a
}

func (f *statsWebFixture) get(t *testing.T, path, token string, status int) []byte {
	t.Helper()
	body := statsWebRequest(t, f.router, http.MethodGet, path, token, "", nil, status)
	f.idle(t, f.reader, f.pid)
	return body
}

func TestAnalyticsStatsAfterWebSignIn(t *testing.T) {
	f := newStatsWebFixture(t)
	a := f.account(t, "Pacific/Kiritimati")
	b := f.account(t, "Etc/GMT+12")
	empty := f.account(t, "UTC")

	now := time.Now().UTC().Truncate(24 * time.Hour)
	dayA := now.AddDate(0, 0, -10)
	dayB := now.AddDate(0, 0, -4)

	insertActivity := func(userID, sport string, at time.Time, distM, elevM, speedMS float64, powerW int, countries []string, excluded bool) string {
		t.Helper()
		id := uuid.NewString()
		f.exec(t, `INSERT INTO activities (
			id, user_id, sport_type, started_at, ended_at, timezone,
			distance_m, elevation_gain_m, elevation_loss_m, avg_speed_ms, avg_power_w,
			moving_time_s, elapsed_time_s, visited_country_codes, exclude_from_stats
		) VALUES ($1,$2,$3,$4,$4::timestamptz + INTERVAL '1 hour','UTC',$5,$6,$6,$7,$8,3600,3700,$9,$10)`,
			id, userID, sport, at, distM, elevM, speedMS, powerW, countries, excluded)
		return id
	}

	actA := insertActivity(a.id, "running", dayA, 14000, 250, 3.9, 270, []string{"DE"}, false)
	blockedA := insertActivity(a.id, "running", dayA.Add(24*time.Hour), 95000, 1200, 5.5, 450, []string{"JP"}, false)
	insertActivity(a.id, "running", dayA.Add(48*time.Hour), 70000, 900, 4.9, 390, []string{"ES"}, true) // excluded
	actB := insertActivity(b.id, "cycling", dayB, 46000, 680, 8.2, 320, []string{"AT", "CH"}, false)

	f.exec(t, `INSERT INTO activity_time_in_zone (activity_id, zone_type, zone_index, seconds)
		VALUES ($1, 'hr', 2, 1500), ($2, 'hr', 2, 9999), ($3, 'hr', 4, 2700)`,
		actA, blockedA, actB)

	policy := pgx.Identifier{"stats_web_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	rule := fmt.Sprintf(`user_id NOT IN ('%s'::uuid,'%s'::uuid,'%s'::uuid) OR (
		current_user::text = '%s'
		AND current_setting('transaction_isolation') = 'repeatable read'
		AND current_setting('transaction_read_only') = 'on'
		AND id <> '%s'::uuid
	)`, a.id, b.id, empty.id, f.requestRole, blockedA)
	f.exec(t, "CREATE POLICY "+policy+" ON public.activities AS RESTRICTIVE FOR SELECT TO "+
		pgx.Identifier{f.requestRole}.Sanitize()+" USING ("+rule+")")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := f.admin.Exec(ctx, "DROP POLICY IF EXISTS "+policy+" ON public.activities"); err != nil {
			t.Errorf("drop stats web policy: %v", err)
		}
	})

	rollingPath := fmt.Sprintf("/api/v1/analytics/year-progression-rolling?metric=distance_m&period_days=30&granularity=day&from=%s&to=%s",
		now.AddDate(0, 0, -20).Format(time.DateOnly), now.Format(time.DateOnly))

	boundRoutes := []string{
		"/api/v1/analytics/year-progression?metric=distance_m",
		rollingPath,
		"/api/v1/analytics/training-volume?granularity=year&metric=distance_m",
		"/api/v1/analytics/zone-distribution?zone_type=hr&granularity=year",
		"/api/v1/analytics/personal-records",
		"/api/v1/analytics/lifetime-stats",
		"/api/v1/analytics/eddington?metric=km",
		"/api/v1/analytics/distributions?type=sport&metric=distance_m",
		"/api/v1/analytics/distributions?type=country&metric=distance_m",
		"/api/v1/analytics/distributions?type=distance_bucket&metric=distance_m",
		"/api/v1/analytics/yearly-overview",
		"/api/v1/analytics/streaks",
		"/api/v1/analytics/recent-training",
		"/api/v1/analytics/year-ridge",
	}

	t.Run("A/B/A isolation over reused connection on all bound routes", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			acct      statsWebAccount
			dist      float64
			countries int64
			sport     string
			zoneKey   string
			zoneSec   int64
			recAct    string
		}{
			{"A-1", a, 14000, 1, "running", "zone_2", 1500, actA},
			{"B", b, 46000, 2, "cycling", "zone_4", 2700, actB},
			{"A-2", a, 14000, 1, "running", "zone_2", 1500, actA},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var yp struct {
					Years []struct {
						Total float64 `json:"total"`
					} `json:"years"`
				}
				if err := json.Unmarshal(f.get(t, boundRoutes[0], tc.acct.token, http.StatusOK), &yp); err != nil || len(yp.Years) != 1 || yp.Years[0].Total != tc.dist {
					t.Fatalf("year-progression = %+v (%v), want total %v", yp, err, tc.dist)
				}

				var ypr struct {
					Years []struct {
						Points []struct {
							Value float64 `json:"value"`
						} `json:"points"`
					} `json:"years"`
				}
				if err := json.Unmarshal(f.get(t, rollingPath, tc.acct.token, http.StatusOK), &ypr); err != nil || len(ypr.Years) == 0 {
					t.Fatalf("year-progression-rolling = %+v (%v)", ypr, err)
				}
				lastYr := ypr.Years[len(ypr.Years)-1]
				if len(lastYr.Points) == 0 || lastYr.Points[len(lastYr.Points)-1].Value != tc.dist {
					t.Fatalf("year-progression-rolling last point = %+v, want %v", lastYr.Points, tc.dist)
				}

				var tv struct {
					Periods []struct {
						Total   float64            `json:"total"`
						BySport map[string]float64 `json:"by_sport"`
					} `json:"periods"`
				}
				if err := json.Unmarshal(f.get(t, boundRoutes[2], tc.acct.token, http.StatusOK), &tv); err != nil || len(tv.Periods) != 1 || tv.Periods[0].Total != tc.dist || tv.Periods[0].BySport[tc.sport] != tc.dist {
					t.Fatalf("training-volume = %+v (%v), want %s=%v", tv, err, tc.sport, tc.dist)
				}

				var zd struct {
					Periods []struct {
						Zones map[string]int64 `json:"zones"`
					} `json:"periods"`
				}
				if err := json.Unmarshal(f.get(t, boundRoutes[3], tc.acct.token, http.StatusOK), &zd); err != nil || len(zd.Periods) != 1 || zd.Periods[0].Zones[tc.zoneKey] != tc.zoneSec {
					t.Fatalf("zone-distribution = %+v (%v), want %s=%d", zd, err, tc.zoneKey, tc.zoneSec)
				}

				var pr struct {
					Records []database.PersonalRecord `json:"records"`
				}
				if err := json.Unmarshal(f.get(t, boundRoutes[4], tc.acct.token, http.StatusOK), &pr); err != nil || len(pr.Records) != 4 || pr.Records[0].ActivityID != tc.recAct || pr.Records[0].Value != tc.dist {
					t.Fatalf("personal-records = %+v (%v), want %s/%v", pr, err, tc.recAct, tc.dist)
				}

				var ls struct {
					TotalActivities int64   `json:"total_activities"`
					TotalDistanceM  float64 `json:"total_distance_m"`
					Countries       int64   `json:"countries"`
					MaxDayStreak    int     `json:"max_day_streak"`
				}
				if err := json.Unmarshal(f.get(t, boundRoutes[5], tc.acct.token, http.StatusOK), &ls); err != nil || ls.TotalActivities != 1 || ls.TotalDistanceM != tc.dist || ls.Countries != tc.countries || ls.MaxDayStreak != 1 {
					t.Fatalf("lifetime-stats = %+v (%v)", ls, err)
				}

				var edd struct {
					Number    int       `json:"number"`
					TopValues []float64 `json:"top_values"`
				}
				if err := json.Unmarshal(f.get(t, boundRoutes[6], tc.acct.token, http.StatusOK), &edd); err != nil || edd.Number != 1 || len(edd.TopValues) != 1 || edd.TopValues[0] != tc.dist/1000 {
					t.Fatalf("eddington = %+v (%v)", edd, err)
				}

				var dist struct {
					Rows []database.DistributionRow `json:"rows"`
				}
				if err := json.Unmarshal(f.get(t, boundRoutes[7], tc.acct.token, http.StatusOK), &dist); err != nil || len(dist.Rows) != 1 || dist.Rows[0].Label != tc.sport || dist.Rows[0].Value != tc.dist {
					t.Fatalf("distributions(sport) = %+v (%v)", dist, err)
				}
				f.get(t, boundRoutes[8], tc.acct.token, http.StatusOK)
				f.get(t, boundRoutes[9], tc.acct.token, http.StatusOK)

				var yo struct {
					Rows []database.YearlyOverviewRow `json:"rows"`
				}
				if err := json.Unmarshal(f.get(t, boundRoutes[10], tc.acct.token, http.StatusOK), &yo); err != nil || len(yo.Rows) != 1 || yo.Rows[0].DistanceM != tc.dist {
					t.Fatalf("yearly-overview = %+v (%v)", yo, err)
				}

				var st struct {
					MaxStreak     int `json:"max_streak"`
					MaxWeekStreak int `json:"max_week_streak"`
				}
				if err := json.Unmarshal(f.get(t, boundRoutes[11], tc.acct.token, http.StatusOK), &st); err != nil || st.MaxStreak != 1 || st.MaxWeekStreak != 1 {
					t.Fatalf("streaks = %+v (%v)", st, err)
				}

				var recent database.RecentTraining
				wantRecent := 0.0
				if tc.acct == b {
					wantRecent = tc.dist
				}
				if err := json.Unmarshal(f.get(t, boundRoutes[12], tc.acct.token, http.StatusOK), &recent); err != nil || len(recent.Days) != 7 || recent.Total.DistanceM != wantRecent {
					t.Fatalf("recent-training = %+v (%v), want %v", recent, err, wantRecent)
				}

				var ridge database.YearRidge
				if err := json.Unmarshal(f.get(t, boundRoutes[13], tc.acct.token, http.StatusOK), &ridge); err != nil ||
					len(ridge.Years) != 1 || ridge.Years[0].Total.DistanceM != tc.dist || len(ridge.Tours) != 1 || ridge.Tours[0].ID != tc.recAct {
					t.Fatalf("year-ridge = %+v (%v), want only %s", ridge, err, tc.recAct)
				}
			})
		}
	})

	t.Run("empty account, unauthenticated 401, and API-key scopes", func(t *testing.T) {
		for _, path := range boundRoutes {
			f.get(t, path, empty.token, http.StatusOK)
			f.get(t, path, "", http.StatusUnauthorized)
		}
		for _, scope := range []string{middleware.ScopeActivitiesRead, middleware.ScopeHealthRead} {
			body := statsWebRequest(t, f.router, http.MethodPost, "/api/v1/auth/api-keys", a.token, "",
				map[string]any{"name": "Synthetic stats " + scope, "scopes": []string{scope}}, http.StatusCreated)
			var issued struct {
				Key string `json:"key"`
			}
			if err := json.Unmarshal(body, &issued); err != nil || issued.Key == "" {
				t.Fatal("API key was not issued")
			}
			want := http.StatusForbidden
			if scope == middleware.ScopeActivitiesRead {
				want = http.StatusOK
			}
			for _, path := range boundRoutes {
				got := statsWebRequest(t, f.router, http.MethodGet, path, "", issued.Key, nil, want)
				f.idle(t, f.reader, f.pid)
				if want == http.StatusOK && !bytes.Equal(got, f.get(t, path, a.token, http.StatusOK)) {
					t.Fatalf("session and activities:read key responses differ at %s", path)
				}
			}
		}
	})

	t.Run("SQL errors return 500 without leaking internals and keep connection reusable", func(t *testing.T) {
		failRule := fmt.Sprintf(`(%s) AND CASE WHEN current_setting('app.current_user_id', true) = '%s'
			THEN (1 / CASE WHEN user_id = '%s'::uuid THEN 0 ELSE 1 END) > 0 ELSE true END`, rule, a.id, a.id)
		f.exec(t, "ALTER POLICY "+policy+" ON public.activities USING ("+failRule+")")
		defer f.exec(t, "ALTER POLICY "+policy+" ON public.activities USING ("+rule+")")

		for _, path := range boundRoutes {
			body := f.get(t, path, a.token, http.StatusInternalServerError)
			if strings.Contains(string(body), "division") || strings.Contains(string(body), f.requestRole) {
				t.Fatalf("SQL or role detail escaped in HTTP 500 at %s: %s", path, body)
			}
			f.get(t, path, b.token, http.StatusOK)
		}
	})

	t.Run("denied role switch fails closed on all bound routes", func(t *testing.T) {
		denied := testdb.OpenReadonly(t)
		router := statsWebRouter(t, f.admin, denied)
		for _, path := range boundRoutes {
			body := statsWebRequest(t, router, http.MethodGet, path, a.token, "", nil, http.StatusInternalServerError)
			if strings.Contains(string(body), f.requestRole) {
				t.Fatalf("role name escaped at %s: %s", path, body)
			}
			f.idle(t, denied, 0)
		}
	})
}
