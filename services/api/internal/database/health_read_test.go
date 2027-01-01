package database

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// healthReadTrace records the statements of one health answer and can let the
// caller's context end when a chosen statement starts.
type healthReadTrace struct {
	mu         sync.Mutex
	statements []string
	running    int
	overlaps   int
	failAt     int // 1-based statement at which cancel is called, 0 for none
	cancel     context.CancelFunc
}

// healthReadTraced marks the context of a statement that the trace counted.
type healthReadTraced struct{}

func (tr *healthReadTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	// The role of a new connection is not part of an answer.
	if strings.HasPrefix(data.SQL, "SET ROLE ") {
		return ctx
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.statements = append(tr.statements, data.SQL)
	if tr.running++; tr.running > 1 {
		tr.overlaps++
	}
	if tr.cancel != nil && len(tr.statements) == tr.failAt {
		tr.cancel()
	}
	return context.WithValue(ctx, healthReadTraced{}, true)
}

func (tr *healthReadTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(healthReadTraced{}) == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.running--
}

// run calls read and returns the statements it started. With failAt > 0 the
// context of read ends when that statement starts.
func (tr *healthReadTrace) run(t *testing.T, failAt int, read func(context.Context) (any, error)) (any, []string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tr.mu.Lock()
	tr.statements, tr.running, tr.overlaps, tr.failAt, tr.cancel = nil, 0, 0, failAt, cancel
	tr.mu.Unlock()
	result, err := read(ctx)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.cancel = nil
	if tr.overlaps != 0 {
		t.Fatalf("%d statements started while another one ran on the snapshot", tr.overlaps)
	}
	return result, tr.statements, err
}

// healthReadTestPool has one connection under a role that can neither read
// profiles nor health rows of an account it is not bound to.
func healthReadTestPool(t *testing.T, fixture *pgxpool.Pool, tracer pgx.QueryTracer) *pgxpool.Pool {
	t.Helper()
	cfg := fixture.Config()
	cfg.MaxConns = 1
	cfg.ConnConfig.Tracer = tracer
	readonly := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{readonly}.Sanitize())
		return err
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// insertHealthReadAccount stores an account with one distinguishable value in
// each of the eleven health tables and returns its ID and two activities: one
// on a day with health values and one that carries a training load.
func insertHealthReadAccount(t *testing.T, fixture *pgxpool.Pool, zone string, n float64) (account, activity string) {
	t.Helper()
	account = uuid.NewString()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := fixture.Exec(t.Context(), query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`INSERT INTO users(id,username,registration_source,timezone,height_cm) VALUES($1,$1::uuid::text,'test',$2,175)`, account, zone)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for table := range strings.FieldsSeq(`health_blood_pressure health_daily_summary health_fitness_age health_hrv_night_values
			health_readiness_scores health_sleep health_snapshots health_spo2_snapshots health_stress_snapshots
			health_training_load health_weight_entries activities`) {
			if _, err := fixture.Exec(ctx, "DELETE FROM "+table+" WHERE user_id=$1", account); err != nil {
				t.Errorf("delete synthetic rows of %s: %v", table, err)
			}
		}
		if _, err := fixture.Exec(ctx, `DELETE FROM users WHERE id=$1`, account); err != nil {
			t.Errorf("delete synthetic account: %v", err)
		}
	})
	for _, query := range []string{
		`INSERT INTO health_daily_summary(user_id,calendar_date,total_steps,resting_heart_rate,stress_avg,body_battery_max,source_type)
			VALUES($1,'2026-06-16',10000+$2,40+$2,20+$2,60+$2,'garmin'),($1,'2026-06-17',10100+$2,NULL,NULL,NULL,'garmin')`,
		`INSERT INTO health_sleep(user_id,calendar_date,sleep_start_utc,sleep_end_utc,deep_seconds,light_seconds,rem_seconds,score_overall,source_type)
			VALUES($1,'2026-06-16','2026-06-15T20:00:00Z','2026-06-16T04:00:00Z',3600,14400,5400,70+$2,'garmin')`,
		`INSERT INTO health_snapshots(user_id,measured_at_utc,rmssd_ms,source_type) VALUES($1,'2026-06-16T05:00:00Z',40.5+$2,'garmin')`,
		`INSERT INTO health_hrv_night_values(user_id,ts,rmssd_ms,source_type,calendar_date) VALUES($1,'2026-06-14T23:00:00Z',80.5+$2,'garmin_fit','2026-06-15')`,
		`INSERT INTO health_readiness_scores(user_id,calendar_date,score,hrv_weekly_avg_ms,source_type) VALUES($1,'2026-06-16',50+$2,45+$2,'garmin')`,
		`INSERT INTO health_training_load(user_id,calendar_date,atl_acute,source_type) VALUES($1,'2026-06-16',110.5+$2,'garmin')`,
		`INSERT INTO health_stress_snapshots(user_id,measured_at_utc,stress_level,source_type) VALUES($1,'2026-06-16T09:00:00Z',30+$2,'garmin')`,
		`INSERT INTO health_spo2_snapshots(user_id,measured_at_utc,spo2_pct,source_type) VALUES($1,'2026-06-16T09:00:00Z',90+$2,'garmin')`,
		`INSERT INTO health_blood_pressure(user_id,measured_at_utc,systolic,diastolic,source_type) VALUES($1,'2026-06-16T09:00:00Z',110+$2,70+$2,'garmin')`,
		`INSERT INTO health_fitness_age(user_id,calendar_date,fitness_age,source_type) VALUES($1,'2026-06-16',30+$2,'garmin')`,
		`INSERT INTO health_weight_entries(user_id,measured_at_utc,weight_g,source_type) VALUES($1,'2026-06-16T09:00:00Z',70000+$2*1000,'garmin')`,
	} {
		exec(query, account, n)
	}
	activity = uuid.NewString()
	exec(`INSERT INTO activities(id,user_id,sport_type,started_at) VALUES($1,$2,'running','2026-06-16T10:00:00Z')`, activity, account)
	// The load of the day before the HRV value of 16 June.
	exec(`INSERT INTO activities(user_id,sport_type,started_at,timezone,tss) VALUES($1,'running','2026-06-15T12:00:00Z','UTC',70+$2)`, account, n)
	return account, activity
}

// Every health answer is read in one account-bound, read-only snapshot, one
// statement after another, and a failure of any of its statements, of the
// account binding or of the commit publishes nothing.
func TestHealthReadsUseOneSnapshotAndDiscardFailedResults(t *testing.T) {
	fixture := testdb.Open(t)
	account, activity := insertHealthReadAccount(t, fixture, "UTC", 1)
	other, foreign := insertHealthReadAccount(t, fixture, "UTC", 5)
	tr := &healthReadTrace{}
	db := &DB{Pool: healthReadTestPool(t, fixture, tr)}

	const from, to = "2026-06-01", "2026-06-30"
	first := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	last := time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC)
	type reader struct {
		name string
		read func(ctx context.Context, account string) (any, error)
	}
	readers := []reader{
		{"daily summaries", func(ctx context.Context, a string) (any, error) { return db.GetHealthDailySummaries(ctx, a, from, to) }},
		{"sleep", func(ctx context.Context, a string) (any, error) { return db.GetHealthSleep(ctx, a, from, to) }},
		{"hrv", func(ctx context.Context, a string) (any, error) { return db.GetHealthHRV(ctx, a, from, to) }},
		{"weight", func(ctx context.Context, a string) (any, error) { return db.GetHealthWeight(ctx, a, from, to) }},
		{"readiness", func(ctx context.Context, a string) (any, error) { return db.GetHealthReadiness(ctx, a, from, to) }},
		{"training load", func(ctx context.Context, a string) (any, error) { return db.GetHealthTrainingLoad(ctx, a, from, to) }},
		{"stress", func(ctx context.Context, a string) (any, error) { return db.GetHealthStress(ctx, a, from, to) }},
		{"spo2", func(ctx context.Context, a string) (any, error) { return db.GetHealthSpO2(ctx, a, from, to) }},
		{"blood pressure", func(ctx context.Context, a string) (any, error) { return db.GetHealthBloodPressure(ctx, a, from, to) }},
		{"fitness age", func(ctx context.Context, a string) (any, error) { return db.GetHealthFitnessAge(ctx, a, from, to) }},
		{"sleep, default range", func(ctx context.Context, a string) (any, error) { return db.GetHealthSleep(ctx, a, from, "") }},
		{"latest hrv", func(ctx context.Context, a string) (any, error) { return latestHRVEntry(ctx, db, a) }},
		{"latest weight", func(ctx context.Context, a string) (any, error) { return latestHealthRow(ctx, db, a, weightRecords) }},
		{"overview", func(ctx context.Context, a string) (any, error) { return db.GetHealthOverview(ctx, a) }},
		{"activity context", func(ctx context.Context, a string) (any, error) {
			return db.GetHealthContextForActivity(ctx, a, map[string]string{account: activity, other: foreign}[a])
		}},
		{"hrv analysis", func(ctx context.Context, a string) (any, error) { return db.GetHRVAnalysis(ctx, a, first, &last) }},
		{"hrv of today", func(ctx context.Context, a string) (any, error) { return db.GetHRVToday(ctx, a) }},
		{"hrv correlation", func(ctx context.Context, a string) (any, error) { return db.GetHRVCorrelation(ctx, a, first, &last) }},
		{"sleep analysis", func(ctx context.Context, a string) (any, error) { return db.GetSleepAnalytics(ctx, a, first, &last) }},
		{"weight analysis", func(ctx context.Context, a string) (any, error) { return db.GetWeightAnalytics(ctx, a, first, &last) }},
		{"health metrics", func(ctx context.Context, a string) (any, error) { return db.GetHealthMetrics(ctx, a, first, &last) }},
		{"health metrics, up to today", func(ctx context.Context, a string) (any, error) {
			return db.GetHealthMetrics(ctx, a, first, nil)
		}},
	}
	// published tells whether a reader returned anything but its zero value.
	published := func(result any) bool {
		v := reflect.ValueOf(result)
		return v.IsValid() && !v.IsNil()
	}
	for _, r := range readers {
		t.Run(r.name, func(t *testing.T) {
			read := func(ctx context.Context) (any, error) { return r.read(ctx, account) }
			result, statements, err := tr.run(t, 0, read)
			if err != nil || !published(result) {
				t.Fatalf("read = %v, %v", result, err)
			}
			if v := reflect.ValueOf(result); v.Kind() == reflect.Slice && v.Len() == 0 {
				t.Fatal("the reader found none of the stored values")
			}
			n := len(statements)
			if n < 5 || statements[0] != "begin isolation level repeatable read read only" ||
				!strings.HasPrefix(statements[1], "SELECT pg_catalog.set_config('app.current_user_id', $1, true)") ||
				!strings.HasPrefix(statements[2], "SET LOCAL ROLE ") || statements[n-1] != "commit" {
				t.Fatalf("statements = %q, want one bound read-only snapshot", statements)
			}
			for _, statement := range statements[3 : n-1] {
				lower := strings.ToLower(strings.TrimSpace(statement))
				// The check of a stored time zone runs in a savepoint.
				read := strings.HasPrefix(lower, "select") || strings.HasPrefix(lower, "with") || strings.Contains(lower, "savepoint sp_")
				if !read || strings.Contains(lower, "set_config") {
					t.Fatalf("statement %q inside the snapshot, want reads only", statement)
				}
			}
			for failAt := 1; failAt <= n; failAt++ {
				result, _, err := tr.run(t, failAt, read)
				if err == nil || published(result) {
					t.Fatalf("failure at statement %d (%q) published %v, %v", failAt, statements[failAt-1], result, err)
				}
			}
			// The next answer is complete again and the same.
			again, _, err := tr.run(t, 0, read)
			if err != nil || !reflect.DeepEqual(again, result) {
				t.Fatalf("read after the failures = %v, %v, want %v", again, err, result)
			}
			// Another spelling of the account binds the same account.
			if upper, _, err := tr.run(t, 0, func(ctx context.Context) (any, error) { return r.read(ctx, strings.ToUpper(account)) }); r.name != "activity context" &&
				(err != nil || !reflect.DeepEqual(upper, result)) {
				t.Fatalf("read with the account in upper case = %v, %v, want %v", upper, err, result)
			}
			for _, invalid := range []string{"", uuid.Nil.String(), "not-an-account", account + "0"} {
				result, statements, err := tr.run(t, 0, func(ctx context.Context) (any, error) { return r.read(ctx, invalid) })
				if err == nil || published(result) || len(statements) != 0 {
					t.Fatalf("account %q: %v, %v after %q", invalid, result, err, statements)
				}
			}
		})
	}

	// Another account's and an unknown activity are not found, and the reader
	// asks for nothing else: neither the profile nor a health table.
	for name, id := range map[string]string{"another account's": foreign, "unknown": uuid.NewString()} {
		result, statements, err := tr.run(t, 0, func(ctx context.Context) (any, error) {
			return db.GetHealthContextForActivity(ctx, account, id)
		})
		if !errors.Is(err, ErrActivityNotFound) || published(result) {
			t.Fatalf("%s activity: %v, %v", name, result, err)
		}
		if len(statements) != 5 || !strings.Contains(statements[3], "FROM public.activities") {
			t.Fatalf("%s activity: statements %q, want only the read of the activity", name, statements)
		}
	}

	// An account without a profile gets an error where the answer depends on
	// its zone or height, never a day in UTC or a BMI without height.
	missing := uuid.NewString()
	for name, read := range map[string]func(context.Context) (any, error){
		"weight":         func(ctx context.Context) (any, error) { return db.GetHealthWeight(ctx, missing, from, to) },
		"default range":  func(ctx context.Context) (any, error) { return db.GetHealthFitnessAge(ctx, missing, "", "") },
		"hrv":            func(ctx context.Context) (any, error) { return db.GetHealthHRV(ctx, missing, from, to) },
		"overview":       func(ctx context.Context) (any, error) { return db.GetHealthOverview(ctx, missing) },
		"health metrics": func(ctx context.Context) (any, error) { return db.GetHealthMetrics(ctx, missing, first, &last) },
	} {
		result, _, err := tr.run(t, 0, read)
		if !errors.Is(err, errHealthProfileUnavailable) || published(result) {
			t.Fatalf("%s without a profile: %v, %v", name, result, err)
		}
	}
}

// A list whose later row cannot be scanned returns no rows at all.
func TestHealthListDiscardsRowsOnScanFailure(t *testing.T) {
	fixture := testdb.Open(t)
	account, _ := insertHealthReadAccount(t, fixture, "UTC", 1)
	db := &DB{Pool: healthReadTestPool(t, fixture, nil)}
	// The second day has no resting heart rate, which this target cannot hold.
	type restingRate struct{ bpm int }
	rates := healthRows[restingRate]{
		table: "health_daily_summary", key: "calendar_date", window: dayWindow, columns: "resting_heart_rate",
		fields: func(r *restingRate) []any { return []any{&r.bpm} },
	}
	rows, err := getHealthList(t.Context(), db, account, rates, "2026-06-16", "2026-06-16")
	if err != nil || len(rows) != 1 || rows[0].bpm != 41 {
		t.Fatalf("day with a value = %v, %v", rows, err)
	}
	rows, err = getHealthList(t.Context(), db, account, rates, "2026-06-16", "2026-06-17")
	if err == nil || rows != nil {
		t.Fatalf("list with a row that cannot be scanned = %v, %v", rows, err)
	}
	last, err := latestHealthRow(t.Context(), db, account, rates)
	if err == nil || last != nil {
		t.Fatalf("last row that cannot be scanned = %v, %v", last, err)
	}
}

// The profile projection refuses to answer once the users table got row
// security of its own. The readers pass that refusal on: no day in UTC, no
// BMI without height. An activity of another account stays not found, and
// readers that need no profile value still answer.
func TestHealthReadsKeepProfileRefusal(t *testing.T) {
	fixture := testdb.Open(t)
	account, activity := insertHealthReadAccount(t, fixture, "Pacific/Auckland", 1)
	_, foreign := insertHealthReadAccount(t, fixture, "UTC", 5)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tx, err := fixture.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	role := dbrole.ForDatabase(dbrole.Request, fixture.Config().ConnConfig.Database)
	for _, statement := range []string{
		`SET LOCAL lock_timeout = '10s'`,
		`ALTER TABLE public.users ENABLE ROW LEVEL SECURITY`,
		`SELECT pg_catalog.set_config('app.current_user_id', '` + account + `', true)`,
		`SET LOCAL ROLE ` + pgx.Identifier{role}.Sanitize(),
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	// attempt runs read in a savepoint, so that a refusal leaves tx usable.
	attempt := func(read func(*healthRead) (any, error)) (any, error) {
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = savepoint.Rollback(ctx) }()
		return read(&healthRead{tx: savepoint, userID: account})
	}
	refused := func(name string, result any, err error) {
		t.Helper()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "0A000" {
			t.Fatalf("%s: %v, %v, want the refusal of the profile (0A000)", name, result, err)
		}
		if v := reflect.ValueOf(result); v.IsValid() && !v.IsNil() {
			t.Fatalf("%s: published %v with a refused profile", name, result)
		}
	}

	if result, err := attempt(func(r *healthRead) (any, error) { return healthContextOfActivity(ctx, r, foreign) }); !errors.Is(err, ErrActivityNotFound) {
		t.Fatalf("another account's activity = %v, %v, want not found", result, err)
	}
	for name, read := range map[string]func(*healthRead) (any, error){
		"activity context": func(r *healthRead) (any, error) { return healthContextOfActivity(ctx, r, activity) },
		"weight":           func(r *healthRead) (any, error) { return listHealth(ctx, r, weightRecords, "2026-06-01", "2026-06-30") },
		"default range":    func(r *healthRead) (any, error) { return listHealth(ctx, r, sleepRecords, "", "") },
		"hrv":              func(r *healthRead) (any, error) { return latestHealthHRV(ctx, r) },
		"overview":         func(r *healthRead) (any, error) { return healthOverview(ctx, r) },
		"health metrics": func(r *healthRead) (any, error) {
			return healthMetrics(ctx, r, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), nil)
		},
	} {
		result, err := attempt(read)
		refused(name, result, err)
	}
	nights, err := attempt(func(r *healthRead) (any, error) { return listHealth(ctx, r, sleepRecords, "2026-06-01", "2026-06-30") })
	if rows, ok := nights.([]model.HealthSleep); err != nil || !ok || len(rows) != 1 {
		t.Fatalf("sleep with explicit days = %v, %v, want the stored night", nights, err)
	}
}
