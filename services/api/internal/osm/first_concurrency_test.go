package osm

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func (f *firstFixture) waitForTableLock(t *testing.T, pid uint32, table, mode string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for {
		var waiting bool
		if err := f.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_locks WHERE pid=$1 AND relation=$2::text::regclass
        AND mode=$3 AND NOT granted)`, pid, table, mode).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *firstFixture) reader(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := f.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(t.Context(), "SELECT FROM osm_ways"); err != nil {
		t.Fatal(err)
	}
	return tx
}

func TestFirstImportWaitingDDL(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	ctx := t.Context()
	b := f.prepare(t)
	reader := f.reader(t)
	ddl, err := f.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ddl.Release()
	pid := ddl.Conn().PgConn().PID()
	done := make(chan error, 1)
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	go func() {
		_, err := ddl.Exec(wait, "ALTER TABLE osm_ways ADD COLUMN newer integer")
		done <- err
	}()
	f.waitForTableLock(t, pid, "public.osm_ways", "AccessExclusiveLock")
	// A public table read in any builder would queue behind the ALTER.
	if err := b.build(wait, f.Pool, &phaseRecorder{}); err != nil {
		t.Fatal(err)
	}
	if err := reader.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := b.attempt(ctx, f.publisher, f.job, unexpectedPublish); !errors.Is(err, errUseMerge) {
		t.Fatal(err)
	}
	f.check(t, "EXISTS (SELECT FROM pg_attribute WHERE attrelid='osm_ways'::regclass AND attname='newer')")
}

func unexpectedPublish(context.Context, pgx.Tx) error { return errors.New("unexpected publication") }

func TestFirstImportStopDuringWait(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	b := f.build(t)
	reader := f.reader(t)
	defer reader.Rollback(context.Background())
	for _, tc := range []struct{ name, change string }{
		{"lost", "UPDATE background_jobs SET worker_id='another'"},
		{"cancelled", "UPDATE background_jobs SET cancel_requested_at=now()"},
		{"deadline", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			pid := f.publisher.Conn().PgConn().PID()
			done := make(chan error, 1)
			go func() { done <- b.swap(ctx, f.publisher, f.job, unexpectedPublish, time.Minute) }()
			f.waitForTableLock(t, pid, "public.osm_ways", "AccessExclusiveLock")
			// The writer of this row must wait until the failed attempt rolls back.
			// It must then be free to take ownership before the retry starts.
			if tc.change == "" {
				f.exec(t, "UPDATE background_jobs SET updated_at=now()")
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			} else {
				f.exec(t, tc.change)
				if err := <-done; !errors.Is(err, errImportLost) {
					t.Fatal(err)
				}
				f.exec(t, "UPDATE background_jobs SET worker_id='import-worker',cancel_requested_at=NULL")
			}
			f.check(t, "NOT EXISTS(TABLE osm_ways)")
		})
	}
}

func TestFirstImportLostBuilder(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	b := f.prepare(t)
	ctx := t.Context()
	// Block only the first CTAS, then terminate its session. The caller must
	// not interpret loss of that session as a reason to run the merge.
	blocker, err := f.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(context.Background())
	if _, err := blocker.Exec(ctx, "LOCK TABLE staging_sample.osm_ways IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	b.tuning = tuneBuild(gib)
	done := make(chan error, 1)
	go func() { done <- b.build(ctx, f.Pool, &phaseRecorder{}) }()
	var pid int
	for until := time.Now().Add(time.Second); pid == 0 && time.Now().Before(until); {
		if err := f.Pool.QueryRow(ctx, `SELECT coalesce(max(pid),0) FROM pg_locks
      WHERE relation='staging_sample.osm_ways'::regclass AND NOT granted
        AND database=(SELECT oid FROM pg_database WHERE datname=current_database())`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		if pid == 0 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if pid == 0 {
		t.Fatal("builder never started")
	}
	f.exec(t, "SELECT pg_terminate_backend($1)", pid)
	if err := <-done; err == nil || canMerge(ctx, err) {
		t.Fatal(err)
	}
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	f.check(t, "NOT EXISTS(TABLE osm_ways) AND NOT (SELECT is_called FROM osm_ways_way_id_seq)")
	if _, err := f.DropStagingSchemas(ctx); err != nil {
		t.Fatal(err)
	}
	f.check(t, "to_regnamespace('"+b.schema+"') IS NULL")
}

func TestFirstImportWriterCommitsWhileWaiting(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	b := f.build(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := f.publisher.Exec(ctx, "SET default_transaction_isolation='repeatable read'"); err != nil {
		t.Fatal(err)
	}
	writer, err := f.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	if _, err := writer.Exec(ctx, "INSERT INTO osm_route_regions VALUES (30,'other')"); err != nil {
		t.Fatal(err)
	}
	pid := f.publisher.Conn().PgConn().PID()
	done := make(chan error, 1)
	go func() { done <- b.attempt(ctx, f.publisher, f.job, func(context.Context, pgx.Tx) error { return nil }) }()
	f.waitForTableLock(t, pid, "public.osm_route_regions", "AccessExclusiveLock")
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, errUseMerge) {
		t.Fatalf("missed concurrent writer: %v", err)
	}
	f.check(t, "EXISTS(TABLE osm_route_regions) AND NOT EXISTS(TABLE osm_ways)")
}

func TestFirstImportLockedRegionRecord(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	b := f.build(t)
	ctx := t.Context()
	tx, err := f.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, "SELECT FROM osm_import_regions WHERE region_id='sample' FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	if err := b.attempt(ctx, f.publisher, f.job, unexpectedPublish); !errors.Is(err, errSwapBusy) {
		t.Fatal(err)
	}
	f.check(t, "NOT EXISTS(TABLE osm_ways)")
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.attempt(ctx, f.publisher, f.job, regionRecorder("sample", "", []string{"ways"}, time.Now())); err != nil {
		t.Fatal(err)
	}
}

type stagingProbe struct {
	phaseRecorder
	at    int64
	check func() error
	err   error
}

func (p *stagingProbe) SetProgress(n int64) {
	if n == p.at && p.check != nil {
		p.err = p.check()
		p.check = nil
	}
}

func TestFirstImportProtectsStagingDuringBuild(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	ctx := t.Context()
	writer, err := f.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	if _, err := f.publisher.Exec(ctx, "SET idle_in_transaction_session_timeout='30s'"); err != nil {
		t.Fatal(err)
	}
	probe := &stagingProbe{at: 1, check: func() error {
		var timeout string
		if err := f.publisher.QueryRow(ctx, "SHOW idle_in_transaction_session_timeout").Scan(&timeout); err != nil {
			return err
		}
		if timeout != "0" {
			return errors.New("staging lock holder can time out during the build")
		}
		_, err := writer.Exec(ctx, "LOCK TABLE staging_sample.osm_ways IN ROW EXCLUSIVE MODE NOWAIT")
		return err
	}}
	b := &importBuild{staging: "staging_sample", region: "sample", enrich: true}
	ok, err := f.firstImport(ctx, f.publisher, b, f.job, regionRecorder("sample", "", []string{"ways"}, time.Now()), probe)
	if !ok || err != nil || !isLockTimeout(probe.err) {
		t.Fatalf("published=%t err=%v staging lock=%v", ok, err, probe.err)
	}
}
