package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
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

type runningFormWebFixture struct {
	admin, reader *pgxpool.Pool
	router        http.Handler
	requestRole   string
	readonlyRole  string
	passwordHash  string
	pid           int32
}

type runningFormWebAccount struct {
	id, token string
}

const runningFormWebPassword = "synthetic running form sign-in fixture"

func runningFormWebRouter(t *testing.T, admin, reader *pgxpool.Pool) http.Handler {
	t.Helper()
	loginDB := &database.DB{Pool: admin}
	cfg := &config.Config{
		JWTSecret: strings.Repeat("ab", 32), JWTSecretBytes: []byte(strings.Repeat("a", 32)),
		AppURL: "https://skadia.test",
	}
	st := settings.NewStoreForTest(map[string]string{"app.url": cfg.AppURL, "auth.api_keys_enabled": "true"})
	limiter := middleware.NewRateLimiter(t.Context())
	login := auth.NewHandler(loginDB, cfg, st, &auth.Mailer{}, limiter, t.Context())
	// Login and credential revalidation need the ordinary synthetic pool.
	// Only the two running-form handlers use the initially restricted pool.
	return buildRouter(cfg, loginDB, st, limiter, login,
		&handler.Handler{DB: &database.DB{Pool: reader}, Settings: st},
		analyticshandler.NewHandler(loginDB, nil), t.Context())
}

func newRunningFormWebFixture(t *testing.T) *runningFormWebFixture {
	t.Helper()
	admin := testdb.Open(t)
	cfg := admin.Config()
	cfg.MaxConns = 1
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = make(map[string]string)
	}
	cfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
	f := &runningFormWebFixture{
		admin:        admin,
		requestRole:  dbrole.ForDatabase(dbrole.Request, cfg.ConnConfig.Database),
		readonlyRole: dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database),
	}
	var restricted bool
	if err := admin.QueryRow(t.Context(), `SELECT NOT r.rolsuper AND NOT r.rolbypassrls
			AND NOT pg_has_role(r.oid, c.relowner, 'MEMBER') AND c.relrowsecurity
		FROM pg_roles r CROSS JOIN pg_class c
		WHERE r.rolname=$1 AND c.oid='public.activities'::regclass`, f.requestRole).Scan(&restricted); err != nil || !restricted {
		t.Fatalf("installed request role must enforce activity RLS: restricted=%t, err=%v", restricted, err)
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
	f.passwordHash, err = argon2id.CreateHash(runningFormWebPassword, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	f.router = runningFormWebRouter(t, admin, f.reader)
	return f
}

func (f *runningFormWebFixture) idle(t *testing.T, pool *pgxpool.Pool, wantPID int32) int32 {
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
	if err := conn.QueryRow(ctx, `SELECT session_user, current_user,
		COALESCE(current_setting('app.current_user_id',true),''), pg_backend_pid()`).
		Scan(&session, &role, &account, &pid); err != nil {
		t.Fatal(err)
	}
	if session != pool.Config().ConnConfig.User || role != f.readonlyRole || account != "" ||
		conn.Conn().PgConn().TxStatus() != 'I' || (wantPID != 0 && pid != wantPID) {
		t.Fatalf("handler connection not clean/reused: session=%q role=%q bound=%t pid=%d wantPID=%d tx=%c",
			session, role, account != "", pid, wantPID, conn.Conn().PgConn().TxStatus())
	}
	return pid
}

func (f *runningFormWebFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := f.admin.Exec(ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func runningFormWebRequest(t *testing.T, router http.Handler, method, path, token, key string, payload any, status int) []byte {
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

func (f *runningFormWebFixture) account(t *testing.T) runningFormWebAccount {
	t.Helper()
	a := runningFormWebAccount{id: uuid.NewString()}
	username := "test_runform_" + a.id[:8]
	email := username + "@example.test"
	f.exec(t, `INSERT INTO users (id,username,email,password_hash,registration_source,email_verified,is_active)
		VALUES ($1,$2,$3,$4,'test',true,true)`, a.id, username, email, f.passwordHash)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := f.admin.Exec(ctx, "DELETE FROM users WHERE id=$1", a.id); err != nil {
			t.Errorf("delete synthetic running-form account: %v", err)
		}
	})
	body := runningFormWebRequest(t, f.router, http.MethodPost, "/api/v1/auth/login", "", "",
		map[string]string{"email": email, "password": runningFormWebPassword}, http.StatusOK)
	var login struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &login); err != nil || login.Token == "" {
		t.Fatal("real web login did not return a session")
	}
	a.token = login.Token
	return a
}

func (f *runningFormWebFixture) activity(t *testing.T, account, sport string, at time.Time, parent *string, duty *float64) string {
	t.Helper()
	id := uuid.NewString()
	f.exec(t, `INSERT INTO activities
		(id,user_id,sport_type,started_at,ended_at,parent_id,running_form_tier,
		 running_form_duty_factor,running_form_vertical_ratio,running_form_gct_asymmetry_pct)
		VALUES ($1,$2,$3,$4,$4::timestamptz+INTERVAL '1 hour',$5,
		 CASE WHEN $6::real IS NULL THEN NULL ELSE 3 END,$6,
		 CASE WHEN $6::real IS NULL THEN NULL ELSE 0.08 END,
		 CASE WHEN $6::real IS NULL THEN NULL ELSE 1.2 END)`, id, account, sport, at, parent, duty)
	return id
}

func (f *runningFormWebFixture) get(t *testing.T, path, token string, status int) []byte {
	t.Helper()
	body := runningFormWebRequest(t, f.router, http.MethodGet, path, token, "", nil, status)
	f.idle(t, f.reader, f.pid)
	return body
}

func runningFormWebBaseline(t *testing.T, body []byte, count int, duty *float64) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || len(fields) != 4 {
		t.Fatalf("baseline shape: %s (%v)", body, err)
	}
	for _, key := range []string{"duty_factor_median", "vertical_ratio_median", "gct_asymmetry_median", "activity_count"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("baseline missing %s: %s", key, body)
		}
	}
	var got database.RunningFormBaseline
	if err := json.Unmarshal(body, &got); err != nil || got.ActivityCount != count {
		t.Fatalf("baseline: %s (%v), want count %d", body, err, count)
	}
	for i, pair := range [][2]*float64{{got.DutyFactorMedian, duty}, {got.VerticalRatioMedian, nil}, {got.GCTAsymmetryMedian, nil}} {
		want := pair[1]
		if duty != nil && i != 0 {
			value := 0.08
			if i == 2 {
				value = 1.2
			}
			want = &value
		}
		if (pair[0] == nil) != (want == nil) || (want != nil && !(math.Abs(*pair[0]-*want) < 0.000001)) {
			t.Fatalf("baseline metric %d: %s", i, body)
		}
	}
}

func runningFormWebPoints(t *testing.T, body []byte, ids ...string) []database.RunningFormPoint {
	t.Helper()
	var got struct {
		Points []database.RunningFormPoint `json:"points"`
	}
	if err := json.Unmarshal(body, &got); err != nil || got.Points == nil || len(got.Points) != len(ids) {
		t.Fatalf("trend: %s (%v), want %d points", body, err, len(ids))
	}
	// The unchanged SQL orders the projected date, not the timestamp. Check
	// day order without inventing an order between recordings on the same day.
	gotIDs := make([]string, len(got.Points))
	for i, point := range got.Points {
		if point.Tier != 3 || (i > 0 && point.Date < got.Points[i-1].Date) {
			t.Fatalf("trend point %d is not at tier 3 or in day order: %+v", i, point)
		}
		gotIDs[i] = point.ActivityID
	}
	wantIDs := slices.Clone(ids)
	slices.Sort(gotIDs)
	slices.Sort(wantIDs)
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("trend activity IDs: %v, want %v", gotIDs, wantIDs)
	}
	return got.Points
}

func TestRunningFormAfterWebSignIn(t *testing.T) {
	f := newRunningFormWebFixture(t)
	a, b, calendar, visibility := f.account(t), f.account(t), f.account(t), f.account(t)
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -10)
	low, high, blockedValue := 0.30, 0.40, 0.90
	aID := f.activity(t, a.id, "running", day, nil, &low)
	bID := f.activity(t, b.id, "running", day, nil, &high)
	blockedID := f.activity(t, a.id, "running", day.Add(time.Hour), nil, &blockedValue)
	policy := pgx.Identifier{"running_form_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	// Generated UUIDs and installation role names are the only SQL literals.
	rule := fmt.Sprintf(`user_id NOT IN ('%s'::uuid,'%s'::uuid,'%s'::uuid,'%s'::uuid) OR
		(current_user::text='%s' AND current_setting('transaction_isolation')='repeatable read'
		 AND current_setting('transaction_read_only')='on' AND id<>'%s'::uuid)`,
		a.id, b.id, calendar.id, visibility.id, f.requestRole, blockedID)
	f.exec(t, "CREATE POLICY "+policy+" ON public.activities AS RESTRICTIVE FOR SELECT TO "+
		pgx.Identifier{f.requestRole}.Sanitize()+" USING ("+rule+")")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := f.admin.Exec(ctx, "DROP POLICY IF EXISTS "+policy+" ON public.activities"); err != nil {
			t.Errorf("drop synthetic running-form policy: %v", err)
		}
	})
	const baseline = "/api/v1/running-form/baseline"
	const trend = "/api/v1/running-form/trend"

	t.Run("bound role and retained narrower rule on reused connection", func(t *testing.T) {
		for _, tc := range []struct {
			account runningFormWebAccount
			id      string
			duty    *float64
		}{
			{a, aID, &low}, {b, bID, &high}, {a, aID, &low},
		} {
			runningFormWebBaseline(t, f.get(t, baseline, tc.account.token, http.StatusOK), 1, tc.duty)
			runningFormWebPoints(t, f.get(t, trend, tc.account.token, http.StatusOK), tc.id)
		}
	})
	t.Run("empty contracts and real key scopes", func(t *testing.T) {
		runningFormWebBaseline(t, f.get(t, baseline, calendar.token, http.StatusOK), 0, nil)
		runningFormWebPoints(t, f.get(t, trend, calendar.token, http.StatusOK))
		for _, path := range []string{baseline, trend} {
			f.get(t, path, "", http.StatusUnauthorized)
		}
		for _, scope := range []string{middleware.ScopeActivitiesRead, middleware.ScopeHealthRead} {
			body := runningFormWebRequest(t, f.router, http.MethodPost, "/api/v1/auth/api-keys", a.token, "",
				map[string]any{"name": "Synthetic running form " + scope, "scopes": []string{scope}}, http.StatusCreated)
			var issued struct {
				Key string `json:"key"`
			}
			if err := json.Unmarshal(body, &issued); err != nil || issued.Key == "" {
				t.Fatal("scope key was not issued")
			}
			for _, path := range []string{baseline, trend} {
				want := http.StatusForbidden
				if scope == middleware.ScopeActivitiesRead {
					want = http.StatusOK
				}
				got := runningFormWebRequest(t, f.router, http.MethodGet, path, "", issued.Key, nil, want)
				f.idle(t, f.reader, f.pid)
				if want == http.StatusOK && !bytes.Equal(got, f.get(t, path, a.token, http.StatusOK)) {
					t.Fatalf("session and activities:read key differ at %s", path)
				}
			}
		}
	})
	t.Run("UTC range parsing keeps the existing inclusive next midnight", func(t *testing.T) {
		before := f.activity(t, calendar.id, "running", day.Add(-time.Second), nil, &low)
		start := f.activity(t, calendar.id, "running", day, nil, &low)
		last := f.activity(t, calendar.id, "running", day.Add(24*time.Hour-time.Second), nil, &low)
		midnight := f.activity(t, calendar.id, "running", day.Add(24*time.Hour), nil, &low)
		after := f.activity(t, calendar.id, "running", day.Add(24*time.Hour+time.Second), nil, &low)
		date := day.Format("2006-01-02")
		points := runningFormWebPoints(t, f.get(t, trend+"?from="+date+"&to="+date, calendar.token, http.StatusOK), start, last, midnight)
		wantDates := map[string]string{
			start: date, last: date, midnight: day.Add(24 * time.Hour).Format("2006-01-02"),
		}
		for _, point := range points {
			if wantDate := wantDates[point.ActivityID]; point.Date != wantDate {
				t.Fatalf("UTC trend date: %q, want %q", point.Date, wantDate)
			}
		}
		runningFormWebPoints(t, f.get(t, trend+"?from=invalid&to="+date, calendar.token, http.StatusOK), before, start, last, midnight)
		runningFormWebPoints(t, f.get(t, trend+"?from="+date+"&to=invalid", calendar.token, http.StatusOK), start, last, midnight, after)
	})
	t.Run("fused result and inherited parent visibility under request role", func(t *testing.T) {
		merged := f.activity(t, visibility.id, "running", day, nil, &low)
		source := f.activity(t, visibility.id, "running", day.Add(time.Minute), &merged, &blockedValue)
		f.exec(t, `INSERT INTO activity_fusion_memberships (merged_id,source_id,field_key,user_id)
			VALUES ($1,$2,'gps',$3)`, merged, source, visibility.id)
		parent := f.activity(t, visibility.id, "multisport", day.Add(2*time.Hour), nil, nil)
		secondary := f.activity(t, visibility.id, "multisport", day.Add(3*time.Hour), nil, nil)
		child := f.activity(t, visibility.id, "running", day.Add(2*time.Hour+time.Minute), &parent, &high)
		f.activity(t, visibility.id, "running", day.Add(3*time.Hour+time.Minute), &secondary, &blockedValue)
		group := uuid.NewString()
		f.exec(t, `INSERT INTO recording_groups (id,user_id,primary_activity_id,sport_type)
			VALUES ($1,$2,$3,'multisport')`, group, visibility.id, parent)
		f.exec(t, `INSERT INTO recording_group_members (group_id,activity_id)
			VALUES ($1,$2),($1,$3)`, group, parent, secondary)
		if err := (&database.DB{Pool: f.admin}).SetRecordingGroupPrimary(t.Context(), visibility.id, group, parent); err != nil {
			t.Fatal(err)
		}
		median := 0.35
		runningFormWebBaseline(t, f.get(t, baseline, visibility.token, http.StatusOK), 2, &median)
		runningFormWebPoints(t, f.get(t, trend, visibility.token, http.StatusOK), merged, child)
	})
	t.Run("query error is not an empty success and next account still works", func(t *testing.T) {
		failRule := fmt.Sprintf(`(%s) AND CASE WHEN current_setting('app.current_user_id',true)='%s'
			THEN (1 / CASE WHEN user_id='%s'::uuid THEN 0 ELSE 1 END)>0 ELSE true END`, rule, a.id, a.id)
		f.exec(t, "ALTER POLICY "+policy+" ON public.activities USING ("+failRule+")")
		defer f.exec(t, "ALTER POLICY "+policy+" ON public.activities USING ("+rule+")")
		for _, path := range []string{baseline, trend} {
			body := f.get(t, path, a.token, http.StatusInternalServerError)
			if strings.Contains(string(body), "division") || strings.Contains(string(body), f.requestRole) {
				t.Fatal("SQL details escaped in HTTP error")
			}
			body = f.get(t, path, b.token, http.StatusOK)
			if path == baseline {
				runningFormWebBaseline(t, body, 1, &high)
			} else {
				runningFormWebPoints(t, body, bID)
			}
		}
	})
	t.Run("denied role switch fails closed on both routes", func(t *testing.T) {
		denied := testdb.OpenReadonly(t)
		router := runningFormWebRouter(t, f.admin, denied)
		for _, path := range []string{baseline, trend} {
			runningFormWebRequest(t, router, http.MethodGet, path, a.token, "", nil, http.StatusInternalServerError)
			f.idle(t, denied, 0)
		}
	})
	t.Run("cancellation during each bound read leaves a clean next request", func(t *testing.T) {
		for _, path := range []string{baseline, trend} {
			t.Run(strings.TrimPrefix(path, "/api/v1/running-form/"), func(t *testing.T) {
				ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
				defer stop()
				lock, err := f.admin.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_ = lock.Rollback(cleanup)
				}()
				if _, err := lock.Exec(ctx, "LOCK TABLE public.activities IN ACCESS EXCLUSIVE MODE"); err != nil {
					t.Fatal(err)
				}
				requestCtx, cancelRequest := context.WithCancel(ctx)
				defer cancelRequest()
				req := httptest.NewRequestWithContext(requestCtx, http.MethodGet, path, nil)
				req.Header.Set("Authorization", "Bearer "+a.token)
				res := httptest.NewRecorder()
				done := make(chan struct{})
				go func() { defer close(done); f.router.ServeHTTP(res, req) }()
				defer func() {
					cancelRequest()
					select {
					case <-done:
					case <-time.After(5 * time.Second):
						t.Error("canceled running-form request did not end")
					}
				}()
				poll := time.NewTicker(10 * time.Millisecond)
				defer poll.Stop()
				for {
					var waiting bool
					err := f.admin.QueryRow(ctx, `SELECT EXISTS (
						SELECT 1 FROM pg_stat_activity WHERE pid=$1 AND wait_event_type='Lock'
						AND query LIKE '%running_form_%')`, f.pid).Scan(&waiting)
					if err != nil {
						t.Fatal(err)
					}
					if waiting {
						break
					}
					select {
					case <-done:
						t.Fatal("request ended without reaching the blocked running-form query")
					case <-ctx.Done():
						t.Fatal("running-form query did not reach the lock")
					case <-poll.C:
					}
				}
				cancelRequest()
				select {
				case <-done:
				case <-ctx.Done():
					t.Fatal("canceled running-form query did not end")
				}
				if res.Code != http.StatusInternalServerError {
					t.Fatalf("canceled read: HTTP %d, want 500", res.Code)
				}
				if err := lock.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				// pgx may discard a canceled connection; the replacement must
				// start unbound in the same restricted idle role.
				f.pid = f.idle(t, f.reader, 0)
				body := f.get(t, path, b.token, http.StatusOK)
				if path == baseline {
					runningFormWebBaseline(t, body, 1, &high)
				} else {
					runningFormWebPoints(t, body, bID)
				}
			})
		}
	})
}
