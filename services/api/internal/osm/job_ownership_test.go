package osm

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// waitBlockedBy returns once a session waits for a lock that the session
// with the backend pid holds.
func (f *firstFixture) waitBlockedBy(t *testing.T, ctx context.Context, pid uint32) {
	t.Helper()
	for {
		var waiting bool
		if err := f.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_stat_activity
			WHERE $1::int = ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

const restoreJob = `UPDATE background_jobs SET worker_id='import-worker', status='running', cancel_requested_at=NULL`

func (f *firstFixture) restoreOwner(t *testing.T) {
	t.Helper()
	f.exec(t, restoreJob)
	f.exec(t, "UPDATE geo_areas SET working_job_id=$1", f.job)
}

// A removal and an enrichment commit only for the job that still owns the
// area. The job is lost while the change waits for a row, after the first
// ownership check, so only the check before the commit can stop it.
func TestMapWritersStopForLostJob(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	if err := f.ImportRegionFromStaging(t.Context(), "staging_sample", "sample"); err != nil {
		t.Fatal(err)
	}
	const (
		clearFlags = `UPDATE osm_ways SET is_cycleroute=false, cycleroute_network=NULL,
			is_hikeroute=false, hikeroute_network=NULL`
		// Both ways and their owner are present, and no way has a route flag.
		unchanged = `(SELECT count(*)=2 FROM osm_ways WHERE NOT (is_cycleroute OR is_hikeroute))
			AND (SELECT count(*)=2 FROM osm_way_regions WHERE region_id='sample')
			AND EXISTS(SELECT FROM osm_routes WHERE source_region='sample')`
	)
	f.exec(t, clearFlags)
	f.check(t, unchanged)
	writers := []struct {
		name  string
		write func(ctx context.Context, job string) error
	}{
		{"remove", func(ctx context.Context, job string) error { return f.ClearRegionData(ctx, "sample", job) }},
		{"enrich", func(ctx context.Context, job string) error {
			return enrichRouteMembership(ctx, f.Pool, "", job, "sample")
		}},
	}
	losses := []struct{ name, change string }{
		{"other worker", "UPDATE background_jobs SET worker_id='other'"},
		{"ended", "UPDATE background_jobs SET status='failed'"},
		{"cancel requested", "UPDATE background_jobs SET cancel_requested_at=now()"},
		{"area released", "UPDATE geo_areas SET working_job_id=NULL"},
	}
	for _, w := range writers {
		for _, loss := range losses {
			t.Run(w.name+"/"+loss.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				blocker, err := f.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := blocker.Exec(ctx, "SELECT FROM osm_ways FOR UPDATE"); err != nil {
					_ = blocker.Rollback(context.Background())
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { done <- w.write(ctx, f.job) }()
				// Release the rows and join the writer before the fixture
				// gets its owner back, also when the test stops early.
				var result error
				join := sync.OnceFunc(func() {
					_ = blocker.Rollback(context.Background())
					result = <-done
				})
				defer func() {
					join()
					f.restoreOwner(t)
				}()
				f.waitBlockedBy(t, ctx, blocker.Conn().PgConn().PID())
				// The first check takes no lock, so this does not wait.
				if _, err := f.Pool.Exec(ctx, loss.change); err != nil {
					t.Fatal(err)
				}
				join()
				if !errors.Is(result, errJobLost) {
					t.Fatalf("got %v, want %v", result, errJobLost)
				}
				f.check(t, unchanged)
			})
		}
	}

	// The owning job writes as a caller without a job does.
	ctx := t.Context()
	if err := writers[1].write(ctx, f.job); err != nil {
		t.Fatal(err)
	}
	f.check(t, "(SELECT count(*)=2 FROM osm_ways WHERE is_cycleroute AND is_hikeroute)")
	if err := writers[0].write(ctx, f.job); err != nil {
		t.Fatal(err)
	}
	f.check(t, `NOT EXISTS(TABLE osm_ways) AND NOT EXISTS(TABLE osm_way_regions) AND NOT EXISTS(TABLE osm_routes)
		AND NOT EXISTS(TABLE osm_route_members)`)
}

// The check before the commit keeps the job and the area as they are until
// the transaction ends, and a job that is already lost starts no change.
func TestWriteForJobHoldsJobAndArea(t *testing.T) {
	f := newFirstFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	begin := func() pgx.Tx {
		tx, err := f.Pool.BeginTx(ctx, jobTxOptions(f.job))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}

	for _, change := range []string{
		"UPDATE background_jobs SET worker_id='other'",
		"UPDATE background_jobs SET cancel_requested_at=now()",
		"UPDATE geo_areas SET working_job_id=NULL",
	} {
		f.exec(t, change)
		tx := begin()
		err := writeForJob(ctx, tx, f.job, "sample", func() error {
			t.Errorf("change started after %s", change)
			return nil
		})
		if !errors.Is(err, errJobLost) {
			t.Fatalf("%s: got %v, want %v", change, err, errJobLost)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		f.restoreOwner(t)
	}

	for _, change := range []string{
		"UPDATE background_jobs SET status='failed'",
		"UPDATE geo_areas SET working_job_id=NULL",
	} {
		tx := begin()
		if err := writeForJob(ctx, tx, f.job, "sample", func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := f.Pool.Exec(ctx, change)
			done <- err
		}()
		f.waitBlockedBy(t, ctx, tx.Conn().PgConn().PID())
		select {
		case err := <-done:
			t.Fatalf("%s did not wait for the commit: %v", change, err)
		default:
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		f.restoreOwner(t)
	}
}

// A failure to read the job or the area never starts the repair of the
// enrichment's tables, whatever the database reports.
func TestEnrichmentRepairIgnoresJobCheck(t *testing.T) {
	corrupt := &pgconn.PgError{Code: "XX001", Message: "invalid page in block 3 of relation base/1/2"}
	if !repairsEnrichment(corrupt) {
		t.Fatal("a corrupted page of the route update does not start the repair")
	}
	if err := jobCheckError(corrupt); repairsEnrichment(err) || !errors.Is(err, errJobCheck) {
		t.Fatalf("job check failure starts the repair: %v", err)
	}
	if err := jobCheckError(errJobLost); err != errJobLost || jobCheckError(nil) != nil {
		t.Fatalf("lost job changed: %v", err)
	}
}
