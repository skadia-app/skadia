package osm

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// lockTestImport runs an import that takes the region lock and then stops,
// because its source file is missing. It returns the failure code.
func lockTestImport(t *testing.T, ctx context.Context, pool *pgxpool.Pool, reg Region) string {
	t.Helper()
	dir := t.TempDir()
	err := (&Pipeline{Pool: pool, DataDir: dir}).RunPerRegionErr(ctx, reg, PipelineConfig{
		Categories:   []string{"summits"},
		LocalPBFOnly: true,
		SourcePath:   filepath.Join(dir, "absent-latest.osm.pbf"),
	}, &phaseRecorder{})
	pe, ok := errors.AsType[*PipelineError](err)
	if !ok {
		t.Fatalf("err = %v, want *PipelineError", err)
	}
	return pe.Code
}

// The interface shows a text of its own for each way the region lock can
// fail, so the three cases must keep their codes.
func TestRunPerRegionReportsWhyTheLockFailed(t *testing.T) {
	pool := testdb.Open(t)
	reg := Region{ID: "test-lock-codes", Label: "Test"}

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if got, want := lockTestImport(t, cancelled, pool, reg), "osm.import.lock_connection_unavailable"; got != want {
		t.Errorf("without a connection: code = %q, want %q", got, want)
	}

	failing := testdb.OpenFailing(t, "pg_try_advisory_lock")
	if got, want := lockTestImport(t, t.Context(), failing, reg), "osm.import.advisory_lock_failed"; got != want {
		t.Errorf("failed lock statement: code = %q, want %q", got, want)
	}

	holder, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	if _, err := holder.Exec(t.Context(), `SELECT pg_advisory_lock($1)`, regionImportLockKey(reg.ID)); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := holder.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, regionImportLockKey(reg.ID)); err != nil {
			t.Error(err)
		}
	}()
	if got, want := lockTestImport(t, t.Context(), pool, reg), "osm.import.region_already_running"; got != want {
		t.Errorf("lock held elsewhere: code = %q, want %q", got, want)
	}
}

// An import whose release statement fails must not leave the region locked
// on a connection that went back to the pool.
func TestRunPerRegionFreesItsLockAfterAFailedRelease(t *testing.T) {
	pool := testdb.Open(t)
	failing := testdb.OpenFailing(t, "pg_advisory_unlock")
	reg := Region{ID: "test-lock-release", Label: "Test"}

	if got := lockTestImport(t, t.Context(), failing, reg); got != CodeSourceMissing {
		t.Fatalf("code = %q, want %q", got, CodeSourceMissing)
	}
	testdb.WaitAdvisoryLockFree(t, pool, regionImportLockKey(reg.ID))
}
