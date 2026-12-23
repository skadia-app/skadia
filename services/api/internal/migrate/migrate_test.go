package migrate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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
