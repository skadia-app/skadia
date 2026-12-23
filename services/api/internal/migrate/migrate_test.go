package migrate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

type fakeSchemaRow struct {
	value int64
	dirty bool
	err   error
}

func (r fakeSchemaRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	switch d := dest[0].(type) {
	case *int64:
		*d = r.value
	case *bool:
		*d = r.dirty
	default:
		return errors.New("unsupported scan target")
	}
	return nil
}

type fakeSchemaQuerier struct {
	version int64
	dirty   bool
}

func (q fakeSchemaQuerier) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if strings.Contains(sql, "MAX(version)") {
		return fakeSchemaRow{value: q.version}
	}
	return fakeSchemaRow{dirty: q.dirty}
}

func TestReadSchemaVersionRejectsUnknownProvisionals(t *testing.T) {
	_, err := ReadSchemaVersion(context.Background(), fakeSchemaQuerier{version: 900001})
	if err == nil {
		t.Fatal("ReadSchemaVersion should reject provisional versions")
	}
	if !strings.Contains(err.Error(), "unfinalized provisional version 900001") {
		t.Fatalf("error = %v", err)
	}
}

func TestReadSchemaVersionRejectsDirtyStateBeforeNormalization(t *testing.T) {
	_, err := ReadSchemaVersion(context.Background(), fakeSchemaQuerier{version: 900001, dirty: true})
	if err == nil {
		t.Fatal("ReadSchemaVersion should reject dirty provisional aliases")
	}
	if !strings.Contains(err.Error(), "migration version 900001 is dirty") {
		t.Fatalf("error = %v", err)
	}
}

func TestReadSchemaVersionStatusPreservesDirtyState(t *testing.T) {
	status, err := ReadSchemaVersionStatus(context.Background(), fakeSchemaQuerier{version: 370, dirty: true})
	if err != nil {
		t.Fatalf("ReadSchemaVersionStatus returned error: %v", err)
	}
	if status.Version != 370 || !status.Dirty {
		t.Fatalf("status = %+v, want version 370 dirty", status)
	}
}

func TestReadSchemaVersionWrapsDirtyStatusAsError(t *testing.T) {
	_, err := ReadSchemaVersion(context.Background(), fakeSchemaQuerier{version: 370, dirty: true})
	if err == nil {
		t.Fatal("ReadSchemaVersion should still reject dirty state")
	}
}

func TestRequireCurrentSchema(t *testing.T) {
	latest, err := LatestEmbeddedVersion()
	if err != nil || latest == 0 {
		t.Fatalf("LatestEmbeddedVersion = %d, %v", latest, err)
	}
	ctx := context.Background()
	if err := RequireCurrentSchema(ctx, fakeSchemaQuerier{version: latest}); err != nil {
		t.Fatalf("current schema rejected: %v", err)
	}
	if err := RequireCurrentSchema(ctx, fakeSchemaQuerier{version: latest - 1}); err == nil || !strings.Contains(err.Error(), "apply the pending migrations") {
		t.Fatalf("outdated schema error = %v", err)
	}
	if err := RequireCurrentSchema(ctx, fakeSchemaQuerier{version: latest + 1}); err == nil || !strings.Contains(err.Error(), "newer than this binary") {
		t.Fatalf("newer schema error = %v", err)
	}
	if err := RequireCurrentSchema(ctx, fakeSchemaQuerier{version: latest, dirty: true}); err == nil {
		t.Fatal("dirty schema accepted")
	}
}

func TestRetryAfterDeadlock(t *testing.T) {
	deadlock := fmt.Errorf("execute migration: %w", &pgconn.PgError{Code: "40P01"})
	missingTable := fmt.Errorf("execute migration: %w", &pgconn.PgError{Code: "42P01"})
	plain := errors.New("connection lost")
	always := func(err error) []error {
		errs := make([]error, deadlockAttempts+1)
		for i := range errs {
			errs[i] = err
		}
		return errs
	}
	for name, tc := range map[string]struct {
		results   []error
		wantCalls int
		wantErr   error
	}{
		"success":                {[]error{nil}, 1, nil},
		"deadlock, then success": {[]error{deadlock, deadlock, nil}, 3, nil},
		"deadlock every time":    {always(deadlock), deadlockAttempts, deadlock},
		"other database error":   {[]error{missingTable, nil}, 1, missingTable},
		"other error":            {[]error{plain, nil}, 1, plain},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			err := retryAfterDeadlock(t.Context(), time.Nanosecond, func() error {
				calls++
				return tc.results[calls-1]
			})
			if calls != tc.wantCalls || !errors.Is(err, tc.wantErr) {
				t.Fatalf("calls = %d, err = %v; want %d, %v", calls, err, tc.wantCalls, tc.wantErr)
			}
		})
	}

	t.Run("cancelled while waiting", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		err := retryAfterDeadlock(ctx, time.Hour, func() error {
			calls++
			cancel()
			return deadlock
		})
		if calls != 1 || !errors.Is(err, deadlock) || !errors.Is(err, context.Canceled) {
			t.Fatalf("calls = %d, err = %v; want 1, %v and the cancellation", calls, err, deadlock)
		}
	})
}

// privateSchemaPool returns a pool whose unqualified names resolve to a new
// schema first. A test that uses it has its own schema_migrations table and
// leaves the one of the test database alone.
func privateSchemaPool(t *testing.T, maxConns int32) (pool *pgxpool.Pool, schema string) {
	t.Helper()
	ctx := t.Context()
	schema = fmt.Sprintf("migrate_test_%d", time.Now().UnixNano())
	shared := testdb.Open(t)
	if _, err := shared.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := shared.Exec(context.WithoutCancel(ctx), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop %s: %v", schema, err)
		}
	})
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema + ",public"
	cfg.MaxConns = maxConns
	pool, err = pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := ensureSchemaMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool, schema
}

var testLockWait = dbutil.SessionLockWait{Poll: 10 * time.Millisecond, LogEvery: time.Hour, Limit: time.Minute}

// requireRunLockFree fails the test when a session still holds the migration lock.
func requireRunLockFree(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	lock, err := dbutil.TrySessionLock(t.Context(), pool, dbutil.SchemaMigrationsLockKey, "test")
	if err != nil {
		t.Fatal(err)
	}
	if lock == nil {
		t.Fatal("the migration lock is still held")
	}
	lock.Unlock()
}

func TestRunWaitsForAnotherProcess(t *testing.T) {
	ctx := t.Context()
	shared := testdb.Open(t)
	// One connection is enough: the migrations run on the one with the lock.
	pool, schema := privateSchemaPool(t, 1)
	latest, err := LatestEmbeddedVersion()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO schema_migrations (version, dirty) VALUES ($1, false)`, latest); err != nil {
		t.Fatal(err)
	}
	wait := testLockWait
	if err := run(ctx, pool, wait); err != nil {
		t.Fatalf("Run without another process: %v", err)
	}
	requireRunLockFree(t, shared)

	other, err := dbutil.WaitSessionLock(ctx, shared, dbutil.SchemaMigrationsLockKey, "test", wait)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Unlock()

	limited := wait
	limited.Limit = 100 * time.Millisecond
	if err := run(ctx, pool, limited); err == nil || !strings.Contains(err.Error(), "lock not acquired within") {
		t.Fatalf("Run at the wait limit: %v, want it to give up", err)
	}
	cancelled, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	err = run(cancelled, pool, wait)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run with an ending context: %v, want it to stop waiting", err)
	}

	done := make(chan error, 1)
	go func() { done <- run(ctx, pool, wait) }()
	select {
	case err := <-done:
		t.Fatalf("Run finished while another process held the lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	// Run must read the version under the lock. The other process changes it
	// here while Run waits, and Run has to see that change.
	if _, err := shared.Exec(ctx, "UPDATE "+schema+".schema_migrations SET dirty = true"); err != nil {
		t.Fatal(err)
	}
	other.Unlock()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "is dirty") {
			t.Fatalf("Run after the other process left a dirty version: %v, want the dirty refusal", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not go on after the other process released the lock")
	}
	requireRunLockFree(t, shared)
}

func TestApplyMigrationRunsAgainAfterDeadlock(t *testing.T) {
	ctx := t.Context()
	pool, schema := privateSchemaPool(t, 4)
	// As in Run, the migrations run on the connection that holds the lock.
	// The lock must still be there after an attempt was rolled back.
	lock, err := dbutil.WaitSessionLock(ctx, pool, dbutil.SchemaMigrationsLockKey, "test", testLockWait)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()

	for _, m := range []embeddedMigration{
		{version: 1, name: "000001_probe.up.sql"},
		// Runs through applyMigrationAtomically.
		{version: 2, name: "000002_activity_zone_profile.up.sql"},
	} {
		t.Run(m.name, func(t *testing.T) {
			// The sequence counts the attempts: it keeps its value when the
			// transaction of an attempt rolls back. A table left behind by
			// the first attempt would fail the second one.
			attemptsSeq := fmt.Sprintf("attempts_%d", m.version)
			if _, err := pool.Exec(ctx, "CREATE SEQUENCE "+attemptsSeq); err != nil {
				t.Fatal(err)
			}
			statement := fmt.Sprintf(`CREATE TABLE applied_%d (n int);
DO $$
BEGIN
    IF nextval('%s') = 1 THEN
        RAISE EXCEPTION 'injected deadlock' USING ERRCODE = '40P01';
    END IF;
END
$$;`, m.version, attemptsSeq)
			if err := applyMigration(ctx, lock.Conn(), m, statement); err != nil {
				t.Fatalf("migration after one deadlock: %v", err)
			}
			var held int
			if err := lock.Conn().QueryRow(ctx,
				`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND granted AND pid = pg_backend_pid()`).Scan(&held); err != nil || held != 1 {
				t.Fatalf("advisory locks of the session after the deadlock = %d, %v; want the one of the run", held, err)
			}

			var attempts, rows, version int64
			var applied, dirty bool
			if err := pool.QueryRow(ctx, fmt.Sprintf(`
SELECT (SELECT last_value FROM %[1]s.%[2]s),
       to_regclass('%[1]s.applied_%[3]d') IS NOT NULL,
       count(*), max(version), bool_or(dirty)
FROM %[1]s.schema_migrations`, schema, attemptsSeq, m.version)).Scan(&attempts, &applied, &rows, &version, &dirty); err != nil {
				t.Fatal(err)
			}
			if attempts != 2 || !applied || rows != 1 || version != m.version || dirty {
				t.Fatalf("attempts = %d, table applied = %v, schema_migrations = %d row(s) with version %d, dirty %v; want 2, true, 1 row with version %d, clean",
					attempts, applied, rows, version, dirty, m.version)
			}
		})
	}
}

// A migration that keeps failing must leave the database as it did before
// migrations could run again: marked dirty on the usual path, so that the next
// start refuses, and unchanged on the path that records its version in the
// same transaction.
func TestApplyMigrationFailureKeepsTheVersionState(t *testing.T) {
	const (
		deadlock     = "40P01"
		missingTable = "42P01"
	)
	usual := embeddedMigration{version: 2, name: "000002_probe.up.sql"}
	// Runs through applyMigrationAtomically.
	atomic := embeddedMigration{version: 2, name: "000002_activity_zone_profile.up.sql"}
	for name, tc := range map[string]struct {
		migration    embeddedMigration
		code         string
		wantAttempts int64
		wantDirty    bool
	}{
		"deadlock every time": {usual, deadlock, deadlockAttempts, true},
		"other error":         {usual, missingTable, 1, true},
		"deadlock every time, version in the transaction": {atomic, deadlock, deadlockAttempts, false},
		"other error, version in the transaction":         {atomic, missingTable, 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			pool, schema := privateSchemaPool(t, 4)
			if _, err := pool.Exec(ctx, `CREATE SEQUENCE attempts; INSERT INTO schema_migrations (version, dirty) VALUES (1, false)`); err != nil {
				t.Fatal(err)
			}
			statement := fmt.Sprintf(`CREATE TABLE applied (n int);
DO $$
BEGIN
    PERFORM nextval('attempts');
    RAISE EXCEPTION 'injected failure' USING ERRCODE = '%s';
END
$$;`, tc.code)
			err := applyMigration(ctx, pool, tc.migration, statement)
			if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != tc.code {
				t.Fatalf("applyMigration: %v, want the injected error %s", err, tc.code)
			}

			var attempts int64
			var applied bool
			if err := pool.QueryRow(ctx, fmt.Sprintf(
				`SELECT (SELECT last_value FROM %[1]s.attempts), to_regclass('%[1]s.applied') IS NOT NULL`, schema,
			)).Scan(&attempts, &applied); err != nil {
				t.Fatal(err)
			}
			if attempts != tc.wantAttempts || applied {
				t.Fatalf("attempts = %d, table left behind = %v; want %d, false", attempts, applied, tc.wantAttempts)
			}
			version, err := ReadSchemaVersion(ctx, pool)
			if tc.wantDirty {
				if err == nil || !strings.Contains(err.Error(), "migration version 2 is dirty") {
					t.Fatalf("ReadSchemaVersion = %d, %v; want the dirty refusal for version 2", version, err)
				}
				return
			}
			if err != nil || version != 1 {
				t.Fatalf("ReadSchemaVersion = %d, %v; want the clean version 1", version, err)
			}
		})
	}
}
