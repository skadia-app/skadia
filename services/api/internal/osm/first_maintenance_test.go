package osm

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestFirstImportMaintenance(t *testing.T) {
	for _, stage := range []bool{true, false} {
		name := "publication"
		if stage {
			name = "preparation"
		}
		t.Run(name, func(t *testing.T) {
			f := newFirstFixture(t)
			f.stage(t)
			b := &importBuild{staging: "staging_sample", region: "sample", enrich: true}
			table := b.staging + ".osm_ways"
			if !stage {
				b = f.build(t)
				table = b.schema + ".osm_ways"
			}
			mode := "AccessExclusiveLock"
			if stage {
				mode = "ShareLock"
			}
			f.waitForMaintenance(t, table, mode, func(ctx context.Context) error {
				record := regionRecorder("sample", "", []string{"ways"}, time.Now())
				if !stage {
					return b.attempt(ctx, f.publisher, f.job, record)
				}
				published, err := f.firstImport(ctx, f.publisher, b, f.job, record, &phaseRecorder{})
				if err == nil && !published {
					return errUseMerge
				}
				return err
			})
			f.check(t, "EXISTS(TABLE osm_ways)")
		})
	}
}

// Simulate the table lock held by automatic maintenance. Keep it longer
// than both short public budgets and check the lock order while it is held.
func (f *firstFixture) waitForMaintenance(t *testing.T, table, mode string, run func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	holder, err := f.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err = holder.Exec(ctx, "LOCK TABLE "+table+" IN SHARE UPDATE EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	pid := f.publisher.Conn().PgConn().PID()
	done := make(chan error, 1)
	go func() { done <- run(ctx) }()
	f.waitForTableLock(t, pid, table, mode)
	var locked bool
	if err = f.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_locks l JOIN pg_class c ON c.oid=l.relation
   WHERE l.pid=$1 AND c.relnamespace='public'::regnamespace AND l.granted)`, pid).Scan(&locked); err != nil {
		t.Fatal(err)
	}
	if locked {
		t.Error("publisher already holds a public table lock")
	}
	err = pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SET LOCAL lock_timeout='200ms';
       SELECT FROM public.osm_ways;
       INSERT INTO public.osm_route_regions VALUES (30,'other');
       DELETE FROM public.osm_route_regions WHERE osm_id=30;
       SELECT FROM background_jobs FOR UPDATE NOWAIT;
       SELECT FROM geo_areas FOR UPDATE NOWAIT;
       SELECT FROM osm_import_regions FOR UPDATE NOWAIT`)
		return err
	})
	if err != nil {
		t.Errorf("blocked public reader or writer: %v", err)
	}
	select {
	case err := <-done:
		t.Fatalf("gave up before maintenance finished: %v", err)
	case <-time.After(5250 * time.Millisecond):
	}
	if err = holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}

func TestFirstImportPersistentMaintenance(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	b := f.build(t)
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	holder, err := f.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err = holder.Exec(ctx, "LOCK TABLE staging_sample.osm_ways,"+b.schema+".osm_ways IN SHARE UPDATE EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	published, err := f.firstImport(ctx, f.publisher, &importBuild{staging: b.staging, region: b.region}, f.job, unexpectedPublish, &phaseRecorder{})
	if published || err != nil || time.Since(start) < time.Second {
		t.Errorf("preparation fallback after %s: %t, %v", time.Since(start), published, err)
	}
	start = time.Now()
	err = b.swap(ctx, f.publisher, f.job, unexpectedPublish, time.Second)
	if !errors.Is(err, errUseMerge) || time.Since(start) < time.Second {
		t.Errorf("publication fallback after %s: %v", time.Since(start), err)
	}
	f.check(t, "NOT EXISTS(TABLE osm_ways)")
}

func TestFirstImportLockedCleanup(t *testing.T) {
	for _, release := range []bool{true, false} {
		name := "sweep"
		if release {
			name = "retry after merge"
		}
		t.Run(name, func(t *testing.T) {
			f := newFirstFixture(t)
			f.stage(t)
			ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
			defer cancel()
			reader, err := f.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Rollback(context.Background())
			// A zero retry window permits just the first publication attempt.
			b := &importBuild{staging: "staging_sample", region: "sample", enrich: true}
			probe := &stagingProbe{at: importTotal() - 1, check: func() error {
				_, err := reader.Exec(ctx, "SELECT FROM "+b.schema+".osm_ways")
				return err
			}}
			save := regionRecorder(b.region, "", []string{"ways"}, time.Now())
			record := func(ctx context.Context, tx pgx.Tx) error {
				if err := save(ctx, tx); err != nil {
					return err
				}
				if release {
					return reader.Commit(ctx)
				}
				return nil
			}
			swapped, err := f.publishOrMerge(ctx, f.publisher, b, f.job, record, probe)
			if swapped || err != nil || probe.err != nil || !b.retryDiscard {
				t.Fatalf("swapped=%t, err=%v, reader=%v, deferred=%t", swapped, err, probe.err, b.retryDiscard)
			}
			f.check(t, "(SELECT count(*)=2 FROM osm_ways) AND (SELECT count(*)=4 FROM osm_route_way_members) AND (SELECT status='imported' FROM osm_import_regions)")
			if !release {
				f.sweepWhileLocked(t, ctx, b, reader)
			}
			if schemaExists(t, f.Pipeline, b.schema) {
				t.Fatal("build schema survived cleanup")
			}
		})
	}
}

func (f *firstFixture) sweepWhileLocked(t *testing.T, ctx context.Context, b *importBuild, reader pgx.Tx) {
	t.Helper()
	// The still locked schema sorts before staging_sample.
	_, err := f.DropStagingSchemas(ctx)
	if !errors.Is(err, errDropBusy) || !schemaExists(t, f.Pipeline, b.schema) || schemaExists(t, f.Pipeline, b.staging) {
		t.Fatalf("sweep did not skip just the locked schema: %v", err)
	}
	if err := reader.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.DropStagingSchemas(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestFirstImportCleanupFailure(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	ctx := t.Context()
	b := &importBuild{staging: "staging_sample", region: "sample"}
	probe := &stagingProbe{at: importTotal() - 1, check: func() error {
		// The late public row requires a merge, but the extra object prevents
		// the build schema from being dropped for a reason other than a lock.
		_, err := f.Pool.Exec(ctx, "CREATE TABLE "+b.schema+".extra(id int); INSERT INTO osm_route_regions VALUES(44,'other')")
		return err
	}}
	published, err := f.publishOrMerge(ctx, f.publisher, b, f.job, unexpectedPublish, probe)
	pg, ok := errors.AsType[*pgconn.PgError](err)
	if published || !ok || pg.Code != "2BP01" || probe.err != nil || b.retryDiscard || !schemaExists(t, f.Pipeline, b.schema) {
		t.Fatal(published, err, probe.err, b.retryDiscard)
	}
	f.check(t, "NOT EXISTS(TABLE osm_ways) AND EXISTS(TABLE osm_route_regions)")
}
