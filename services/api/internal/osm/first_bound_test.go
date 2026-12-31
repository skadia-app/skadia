package osm

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// A server that binds its sessions publishes the first import by replacing
// the empty tables, as one without binding does, and does not merge the
// rows a second time.
func TestFirstImportReplacesTablesWhenBound(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	pool, sw := f.boundMaps(t, 4)
	ctx := dbaccount.MapStructure(t.Context())
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	f.exec(t, "CREATE TABLE before_import AS SELECT name, to_regclass('public.'||name)::oid AS id FROM unnest($1::text[]) name", importNames(""))

	p := &Pipeline{Pool: pool, CheckSchema: f.CheckSchema}
	record := regionRecorder("sample", "", []string{"ways"}, time.Now())
	published, err := p.publishOrMerge(ctx, conn, &importBuild{staging: "staging_sample", region: "sample"}, f.job, func(ctx context.Context, tx pgx.Tx) error {
		var setting string
		if err := tx.QueryRow(ctx, "SELECT current_setting('row_security')").Scan(&setting); err != nil || setting != "off" {
			t.Errorf("row_security after the check of the job: %q, %v", setting, err)
		}
		return record(ctx, tx)
	}, &phaseRecorder{})
	if err != nil || !published {
		t.Fatalf("published=%t: %v", published, err)
	}
	f.check(t, "(SELECT count(*)>10 AND bool_and(to_regclass('public.'||name)::oid<>id) FROM before_import)")
	f.check(t, "(SELECT count(*)=2 FROM osm_ways) AND (SELECT status='imported' FROM osm_import_regions WHERE region_id='sample')")
	f.checkRouteMembers(t)
	if sw.Reports() != 0 {
		t.Error(sw.ReportCounts())
	}
}

// Only a job that is gone counts as lost. A refusal of the database stays
// one, and every outcome leaves the setting of the transaction as it was.
func TestImportJobCheckWhenBound(t *testing.T) {
	f := newFirstFixture(t)
	pool, _ := f.boundMaps(t, 1)
	ctx := dbaccount.MapStructure(t.Context())
	for _, tc := range []struct {
		name, change, undo string
		code               string
		lost               bool
	}{
		{name: "owned"},
		{name: "cancelled", change: "UPDATE background_jobs SET cancel_requested_at=now()", undo: "UPDATE background_jobs SET cancel_requested_at=NULL", lost: true},
		{name: "other worker", change: "UPDATE background_jobs SET worker_id='other'", undo: "UPDATE background_jobs SET worker_id='import-worker'", lost: true},
		{name: "refused", change: grantOnJobs("REVOKE SELECT", "FROM"), undo: grantOnJobs("GRANT SELECT", "TO"), code: "42501"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.change != "" {
				f.exec(t, tc.change)
				defer f.exec(t, tc.undo)
			}
			for _, setting := range []string{"off", "on"} {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				if _, err := tx.Exec(ctx, "SET LOCAL row_security="+setting); err != nil {
					t.Fatal(err)
				}
				err = checkImportJob(ctx, tx, f.job, "sample", publishJob)
				pg, refused := errors.AsType[*pgconn.PgError](err)
				if errors.Is(err, errJobLost) != tc.lost || refused != (tc.code != "") || refused && pg.Code != tc.code || (err == nil) != (!tc.lost && !refused) {
					t.Errorf("row_security %s: %v", setting, err)
				}
				var after string
				if err := tx.QueryRow(ctx, "SELECT current_setting('row_security')").Scan(&after); err != nil || after != setting {
					t.Errorf("row_security was %s, is %q, %v", setting, after, err)
				}
				if err := tx.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// The merge asks for the job in the same way. When the database refuses the
// check, before the build or at the publication, the import ends with that
// error and hands nothing over. A lock that is taken still leads to the merge.
func TestRefusedJobCheckDoesNotMerge(t *testing.T) {
	for name, right := range map[string]string{"before the build": "SELECT", "at the publication": "UPDATE"} {
		t.Run(name, func(t *testing.T) {
			f := newFirstFixture(t)
			f.stage(t)
			pool, _ := f.boundMaps(t, 4)
			ctx := dbaccount.MapStructure(t.Context())
			conn, err := pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Release()
			f.exec(t, grantOnJobs("REVOKE "+right, "FROM"))

			b := &importBuild{staging: "staging_sample", region: "sample"}
			p := &Pipeline{Pool: pool, CheckSchema: f.CheckSchema}
			published, err := p.firstImport(ctx, conn, b, f.job, regionRecorder("sample", "", []string{"ways"}, time.Now()), &phaseRecorder{})
			pg, ok := errors.AsType[*pgconn.PgError](err)
			if published || !errors.Is(err, errJobCheck) || !ok || pg.Code != "42501" {
				t.Errorf("published=%t: %v", published, err)
			}
			f.check(t, "NOT EXISTS(TABLE osm_ways) AND EXISTS(TABLE staging_sample.osm_ways)")
			f.check(t, "(SELECT count(*)=0 FROM pg_namespace WHERE nspname='"+b.schema+"')")
		})
	}
	taken := &pgconn.PgError{Code: "55P03", Severity: "ERROR"}
	if !canMerge(t.Context(), jobCheckError(taken)) || !canMerge(t.Context(), fmt.Errorf("%w: %w", errUseMerge, jobCheckError(errors.New("busy")))) {
		t.Error("a taken lock no longer leads to the merge")
	}
}

func grantOnJobs(verb, direction string) string {
	return `DO $$ BEGIN EXECUTE format('` + verb + ` ON background_jobs ` + direction + ` %I', public.skadia_db_role('sk_task_maps')); END $$`
}
