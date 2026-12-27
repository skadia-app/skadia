package osm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

func TestFirstImportChangesBeforeSwap(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	b := f.build(t)
	ctx := t.Context()
	unexpected := func(context.Context, pgx.Tx) error {
		return errors.New("publication should have stopped before this point")
	}
	for _, tc := range []struct {
		name, change, check, undo string
		want                      error
	}{
		{"row", "INSERT INTO osm_route_regions VALUES (12,'other')", "EXISTS(TABLE osm_route_regions)", "DELETE FROM osm_route_regions", errUseMerge},
		{"index", "CREATE INDEX late ON osm_lifts(name)", "to_regclass('late') IS NOT NULL", "DROP INDEX late", errUseMerge},
		{"column", "ALTER TABLE osm_pois ADD COLUMN late int", "EXISTS(SELECT FROM pg_attribute WHERE attrelid='osm_pois'::regclass AND attname='late')", "ALTER TABLE osm_pois DROP COLUMN late", errUseMerge},
		{"grant", "GRANT SELECT ON osm_ways TO PUBLIC", "EXISTS(SELECT FROM pg_class c, aclexplode(c.relacl) g WHERE c.oid='osm_ways'::regclass AND g.grantee=0)", "REVOKE SELECT ON osm_ways FROM PUBLIC", errUseMerge},
		{"column grant", "GRANT SELECT(name) ON osm_pois TO PUBLIC", "EXISTS(SELECT FROM pg_attribute WHERE attrelid='osm_pois'::regclass AND attacl IS NOT NULL)", "REVOKE SELECT(name) ON osm_pois FROM PUBLIC", errUseMerge},
		{"view", "CREATE VIEW late AS SELECT * FROM osm_lifts", "to_regclass('late') IS NOT NULL", "DROP VIEW late", errUseMerge},
		{"dirty", "UPDATE schema_migrations SET dirty=true WHERE version=(SELECT max(version) FROM schema_migrations)", "EXISTS(SELECT FROM schema_migrations WHERE dirty)", "UPDATE schema_migrations SET dirty=false WHERE dirty", errUseMerge},
		{"cancelled", "UPDATE background_jobs SET cancel_requested_at=now()", "NOT EXISTS(TABLE osm_ways)", "UPDATE background_jobs SET cancel_requested_at=NULL", errImportLost},
		{"worker", "UPDATE background_jobs SET worker_id='other'", "NOT EXISTS(TABLE osm_ways)", "UPDATE background_jobs SET worker_id='import-worker'", errImportLost},
		{"area", "UPDATE geo_areas SET working_job_id=NULL", "NOT EXISTS(TABLE osm_ways)", "UPDATE geo_areas SET working_job_id='" + f.job + "'", errImportLost},
		{"toast options", "ALTER TABLE osm_ways SET (toast.autovacuum_enabled=false)", "EXISTS (SELECT FROM pg_class WHERE oid=(SELECT reltoastrelid FROM pg_class WHERE oid='osm_ways'::regclass) AND reloptions IS NOT NULL)", "ALTER TABLE osm_ways RESET (toast.autovacuum_enabled)", errUseMerge},
		{"index statistics", "ALTER INDEX idx_osm_ways_name_lower ALTER COLUMN 1 SET STATISTICS 1000", "(SELECT attstattarget=1000 FROM pg_attribute WHERE attrelid='idx_osm_ways_name_lower'::regclass AND attnum=1)", "ALTER INDEX idx_osm_ways_name_lower ALTER COLUMN 1 SET STATISTICS -1", errUseMerge},
		{"sequence owner", "ALTER SEQUENCE osm_ways_way_id_seq OWNED BY NONE", "pg_get_serial_sequence('osm_ways','way_id') IS NULL", "ALTER SEQUENCE osm_ways_way_id_seq OWNED BY osm_ways.way_id", errUseMerge},
		{"sequence", "SELECT nextval('osm_ways_way_id_seq')", "(SELECT is_called FROM osm_ways_way_id_seq)", "ALTER SEQUENCE osm_ways_way_id_seq RESTART WITH 1", errUseMerge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.exec(t, tc.change)
			defer f.exec(t, tc.undo)
			err := b.attempt(ctx, f.publisher, f.job, unexpected)
			if !errors.Is(err, tc.want) || canMerge(ctx, err) != (tc.want == errUseMerge) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			f.check(t, tc.check)
			f.check(t, "NOT EXISTS(TABLE osm_ways)")
		})
	}
}

func TestFirstImportLocksAndRecovery(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	ctx := t.Context()
	for _, form := range []string{"migrated", "replaced"} {
		t.Run(form, func(t *testing.T) {
			if form == "replaced" {
				f.exec(t, `ALTER TABLE osm_ways DROP COLUMN id;
					ALTER TABLE osm_ways ADD COLUMN test_value int;
					ALTER INDEX idx_osm_ways_geom RENAME TO osm_ways_geom_idx;
					ALTER TABLE osm_route_regions DROP CONSTRAINT osm_route_regions_pkey;
					CREATE UNIQUE INDEX import_routes ON osm_route_regions(osm_id,region_id)`)
				opts := defaultRepairOptions()
				opts.forceDropRename = true
				for _, name := range importNames("") {
					if _, _, err := repairCorruptedTableWith(ctx, f.Pool, name, opts); err != nil {
						t.Fatal(err)
					}
				}
			}
			reader, err := f.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Release()
			tx, err := reader.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			const query = "SELECT count(*) FROM osm_ways"
			var count int
			if err := tx.QueryRow(ctx, query).Scan(&count); err != nil || count != 0 {
				t.Fatal(count, err)
			}
			snapshot, err := f.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
			if err != nil {
				t.Fatal(err)
			}
			defer snapshot.Rollback(context.Background())
			if _, err := snapshot.Exec(ctx, "SELECT pg_current_snapshot()"); err != nil {
				t.Fatal(err)
			}
			b := f.build(t)
			record := func(context.Context, pgx.Tx) error { return nil }
			if err := b.swap(ctx, f.publisher, f.job, record, time.Second); !errors.Is(err, errUseMerge) {
				t.Fatalf("active reader: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			lock, err := dbutil.TrySessionLock(ctx, f.Pool, dbutil.SchemaMigrationsLockKey, "test migration")
			if err != nil || lock == nil {
				t.Fatal(err)
			}
			if err := b.attempt(ctx, f.publisher, f.job, record); !errors.Is(err, errSwapBusy) {
				t.Errorf("migration: %v", err)
			}
			lock.Unlock()
			if err := b.swap(ctx, f.publisher, f.job, record, 0); err != nil {
				t.Fatal(err)
			}
			if err := reader.QueryRow(ctx, query).Scan(&count); err != nil || count != 2 {
				t.Fatal(count, err)
			}
			if err := snapshot.QueryRow(ctx, query).Scan(&count); err != nil || count != 0 {
				t.Fatal(count, err)
			}
			if err := snapshot.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := f.ClearRegionData(ctx, "sample"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestFirstImportConnectionLost(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	b := f.build(t)
	ctx := t.Context()
	err := b.attempt(ctx, f.publisher, f.job, func(ctx context.Context, tx pgx.Tx) error {
		f.exec(t, "SELECT pg_terminate_backend($1)", tx.Conn().PgConn().PID())
		return nil
	})
	if !errors.Is(err, errUncertain) || canMerge(ctx, err) {
		t.Fatal(err)
	}
	f.check(t, "NOT EXISTS(TABLE osm_ways)")
}

func TestFirstImportFallbackClassification(t *testing.T) {
	ctx := t.Context()
	for _, err := range []error{context.DeadlineExceeded, context.Canceled, errors.New("connection lost"), errImportLost,
		errors.Join(errUseMerge, errUncertain), &pgconn.PgError{Code: "53100", Severity: "ERROR"},
		&pgconn.PgError{Code: "57014", Severity: "ERROR", Message: "canceling statement due to user request"}} {
		if canMerge(ctx, err) {
			t.Errorf("unsafe fallback: %v", err)
		}
	}
	if !canMerge(ctx, &pgconn.PgError{Code: "23505", Severity: "ERROR"}) {
		t.Error("expected fallback after a failed private unique index build")
	}
}

func TestFirstImportPublish(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	f.exec(t, `CREATE TABLE osm_ways_noded (way_id bigint DEFAULT nextval('osm_ways_way_id_seq'));
		ALTER SEQUENCE osm_ways_way_id_seq RESTART WITH 42;
		ALTER SEQUENCE osm_trails_id_seq RESTART WITH 61;
		ALTER SEQUENCE osm_pois_id_seq RESTART WITH 79;
		COMMENT ON TABLE osm_ways IS 'map';
		COMMENT ON COLUMN osm_ways.geom IS 'path';
		GRANT SELECT(name) ON osm_pois TO PUBLIC;
		DROP INDEX idx_osm_ways_geom`)
	b := f.build(t)
	f.check(t, "NOT EXISTS(TABLE osm_ways) AND NOT (SELECT is_called FROM osm_ways_way_id_seq)")
	abort := errors.New("stop before commit")
	if err := b.attempt(t.Context(), f.publisher, f.job, func(context.Context, pgx.Tx) error { return abort }); err == nil || !strings.Contains(err.Error(), abort.Error()) {
		t.Fatalf("rollback: %v", err)
	}
	f.check(t, "NOT EXISTS(TABLE osm_ways) AND NOT (SELECT is_called FROM osm_ways_way_id_seq)")
	if err := b.swap(t.Context(), f.publisher, f.job, func(context.Context, pgx.Tx) error { return nil }, time.Second); err != nil {
		t.Fatal(err)
	}
	f.check(t, `(SELECT count(*)=2 AND min(id)=61 AND min(way_id)=42 AND bool_and(is_cycleroute AND is_hikeroute AND cycleroute_network='ncn' AND hikeroute_network='iwn') FROM osm_ways)
		AND (SELECT count(*)=3 FROM osm_routes) AND (SELECT count(*)=3 FROM osm_route_way_members)
		AND (SELECT name='latest' FROM osm_ways WHERE osm_id=1) AND (SELECT highway='ferry' FROM osm_ways WHERE osm_id=2)
		AND (SELECT ST_IsValid(geom) FROM osm_forests) AND (SELECT id=79 FROM osm_pois)
		AND obj_description('osm_ways'::regclass)='map' AND to_regclass('osm_ways_geom_idx') IS NOT NULL`)
	f.exec(t, "INSERT INTO osm_ways_noded DEFAULT VALUES")
	f.check(t, "(SELECT way_id=44 FROM osm_ways_noded) AND nextval('osm_ways_way_id_seq')=45 AND nextval('osm_trails_id_seq')=63 AND nextval('osm_pois_id_seq')=80")
}

func TestFirstImportLostReplyAfterCommit(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	ctx := t.Context()
	b := &importBuild{staging: "staging_sample", region: "sample", enrich: true}
	record := regionRecorder("sample", "", []string{"ways"}, time.Now())
	// Commit on the server and cut the session before the transaction owner
	// can receive a successful COMMIT. It must not issue a replacement write.
	published, err := f.firstImport(ctx, f.publisher, b, f.job, func(ctx context.Context, tx pgx.Tx) error {
		pid := tx.Conn().PgConn().PID()
		if err := record(ctx, tx); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		f.exec(t, "SELECT pg_terminate_backend($1)", pid)
		return nil
	}, nopProgress{})
	if published || !errors.Is(err, errUncertain) || canMerge(ctx, err) {
		t.Fatal(published, err)
	}
	f.check(t, "(SELECT count(*)=2 FROM osm_ways) AND (SELECT status='imported' FROM osm_import_regions WHERE region_id='sample')")
	replacement, err := f.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.Release()
	f.publisher = replacement
	f.merge(t, []string{"ways"}, false, true)
	f.check(t, "(SELECT count(*)=2 FROM osm_ways)")
}

func TestFirstImportLocalizedTimeout(t *testing.T) {
	err := &pgconn.PgError{Code: "57014", Severity: "FEHLER", SeverityUnlocalized: "ERROR"}
	if !budgetExpired(err, time.Now().Add(-time.Second)) || budgetExpired(err, time.Now().Add(time.Second)) || canMerge(t.Context(), err) {
		t.Error("only a cancellation at the end of our own probe budget can use the merge")
	}
	err.Code = "23505"
	if !canMerge(t.Context(), err) {
		t.Error("expected a recoverable error independent of server locale")
	}
}

func TestFirstImportSlowProbe(t *testing.T) {
	f := newFirstFixture(t)
	tx, err := f.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `ALTER TABLE osm_ways RENAME TO original;
    CREATE VIEW osm_ways AS SELECT 1 FROM pg_sleep(5)`); err != nil {
		t.Fatal(err)
	}
	if err := checkEmpty(t.Context(), tx); !errors.Is(err, errUseMerge) {
		t.Fatalf("slow probe: %v", err)
	}
}

func TestFirstImportSchemaReadBudget(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	b := f.build(t)
	b.checkSchema = func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "SELECT pg_sleep(4)")
		return fmt.Errorf("read schema version: %w", err)
	}
	err := b.attempt(t.Context(), f.publisher, f.job, unexpectedPublish)
	if !errors.Is(err, errUseMerge) || !canMerge(t.Context(), err) {
		t.Fatalf("slow schema check: %v", err)
	}
	f.check(t, "NOT EXISTS(TABLE osm_ways)")
}

func TestFirstImportCorruptPublicProbe(t *testing.T) {
	f := newFirstFixture(t)
	tx, err := f.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `ALTER TABLE osm_ways RENAME TO original;
		CREATE FUNCTION damaged_page() RETURNS int LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'test page' USING ERRCODE='XX001', SCHEMA='public', TABLE='osm_ways';
		END $$;
		CREATE VIEW osm_ways AS SELECT * FROM damaged_page()`); err != nil {
		t.Fatal(err)
	}
	err = checkEmpty(t.Context(), tx)
	schema, table, _ := extractCorruptedRelation(err)
	if !errors.Is(err, errUseMerge) || schema != "public" || table != "osm_ways" {
		t.Fatalf("missing public table diagnosis: %v", err)
	}
}
