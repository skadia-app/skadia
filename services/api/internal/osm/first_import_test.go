package osm

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
)

type firstFixture struct {
	*Pipeline
	job       string
	publisher *pgxpool.Conn
}

func newFirstFixture(t *testing.T) *firstFixture {
	t.Helper()
	return newFirstFixtureAt(t, installation.DSN(t))
}

func newFirstFixtureAt(t *testing.T, url string) *firstFixture {
	t.Helper()
	ctx := t.Context()
	pool, job := osmtest.ImportWorker(t, url)
	publisher, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Release)
	f := &firstFixture{
		Pipeline: &Pipeline{Pool: pool, DataDir: t.TempDir(), DBURL: url,
			CheckSchema: func(ctx context.Context, tx pgx.Tx) error { return migrate.RequireCurrentSchema(ctx, tx) },
		},
		job: job, publisher: publisher,
	}
	f.exec(t, `INSERT INTO geo_areas(id,kind,label,min_lon,min_lat,max_lon,max_lat,features,working_job_id,working_step)
		VALUES('sample','catalog','Sample',0,0,2,2,'{}',$1,'osm_import')`, f.job)
	f.exec(t, `INSERT INTO osm_import_regions(region_id,label,continent,categories,status)
		VALUES('sample','Sample','test','{}','importing')`)
	return f
}

func (f *firstFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (f *firstFixture) check(t *testing.T, sql string) {
	t.Helper()
	var ok bool
	if err := f.Pool.QueryRow(t.Context(), "SELECT "+sql).Scan(&ok); err != nil || !ok {
		t.Fatalf("%s: %v %v", sql, ok, err)
	}
}

func (f *firstFixture) stage(t *testing.T) {
	t.Helper()
	f.exec(t, "CREATE SCHEMA staging_sample")
	for table, cols := range stagingColumns() {
		var names []string
		for _, c := range cols {
			switch c {
			case "area_id", "way_id", "relation_id", "id":
				names = append(names, "NULL::bigint AS "+c)
			default:
				names = append(names, c)
			}
		}
		f.exec(t, "CREATE TABLE staging_sample."+table+" AS SELECT "+strings.Join(names, ",")+" FROM public."+table+" WITH NO DATA")
	}
	f.exec(t, `
		INSERT INTO staging_sample.osm_ways(osm_id,name,highway,geom) VALUES
		(1,'old','path',ST_GeomFromText('LINESTRING(1 1,1.1 1)',4326)),
		(1,'latest','track',ST_GeomFromText('LINESTRING(1 1,1.2 1)',4326)),
		(2,'boat','ferry',ST_GeomFromText('LINESTRING(4 4,4 5)',4326)),
		(2,'road','track',ST_GeomFromText('LINESTRING(4 4,4 5)',4326));
		INSERT INTO staging_sample.osm_routes(osm_id,route,network,geom)
		SELECT 5,route,network,ST_GeomFromText('MULTILINESTRING((1 1,1.2 1))',4326)
		FROM (VALUES ('bicycle','lcn'),('bicycle','ncn'),('foot','iwn')) AS routes(route,network);
		INSERT INTO staging_sample.osm_route_members VALUES
			(5,1,'forward','relation'),(5,1,'forward','relation'),(5,1,'backward','relation'),
			(5,2,'','relation'),(5,99,'','relation'),
			(8,1,'','relation'); -- Missing route, unlike the missing way above.
		INSERT INTO staging_sample.osm_forests(osm_id,geom) VALUES
			(6,ST_GeomFromText('POLYGON((0 0,1 1,0 1,1 0,0 0))',4326));
		INSERT INTO staging_sample.osm_pois(osm_id,osm_type,category,type,geom)
			VALUES (7,'N','summit','peak',ST_SetSRID(ST_Point(1,1),4326))`)
}

func (f *firstFixture) checkRouteMembers(t *testing.T) {
	t.Helper()
	f.check(t, `(SELECT bool_and(route_osm_id=5 AND source_region='sample')
		AND array_agg(way_osm_id ORDER BY way_osm_id)=ARRAY[1,1,2,99]::bigint[] FROM osm_route_members)`)
}

func (f *firstFixture) prepare(t *testing.T) *importBuild {
	t.Helper()
	ctx := t.Context()
	b := &importBuild{checkSchema: f.CheckSchema, staging: "staging_sample", region: "sample"}
	if err := pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
		if err := b.lockInput(ctx, tx); err != nil {
			return err
		}
		return b.prepare(ctx, tx)
	}); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	return b
}

func (f *firstFixture) build(t *testing.T) *importBuild {
	t.Helper()
	b := f.prepare(t)
	if err := b.build(t.Context(), f.Pool, &phaseRecorder{}); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestFirstImportEveryTableMustBeEmpty(t *testing.T) {
	f := newFirstFixture(t)
	ctx := t.Context()
	for _, name := range importNames("") {
		t.Run(name, func(t *testing.T) {
			tx, err := f.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			// Substitute a one-row heap to isolate the probe from row constraints.
			if _, err := tx.Exec(ctx, "ALTER TABLE public."+name+" RENAME TO original; CREATE TABLE public."+name+" AS SELECT 1 AS item"); err != nil {
				t.Fatal(err)
			}
			if err := checkEmpty(ctx, tx); !errors.Is(err, errUseMerge) {
				t.Fatalf("missed %s: %v", name, err)
			}
		})
	}
}

func TestFirstImportNamedNotNullBeforePrimaryKey(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	b := f.prepare(t)
	// osm_ways kept its original constraint names after a table rename.
	// Check the generated order even on servers that accept either order.
	for _, table := range b.tables {
		if table.Name != "osm_ways" {
			continue
		}
		sql := table.finishSQL(b.schema)
		notNull := strings.Index(sql, "ADD CONSTRAINT osm_trails_id_not_null NOT NULL id")
		primary := strings.Index(sql, "ADD CONSTRAINT osm_trails_pkey PRIMARY KEY")
		if notNull < 0 || primary < 0 || notNull > primary {
			t.Fatalf("expected the named NOT NULL before the primary key, got offsets %d and %d", notNull, primary)
		}
		return
	}
	t.Fatal("osm_ways missing from build")
}

func TestFirstImportBuildPool(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	ctx := t.Context()
	b := f.prepare(t)
	cfg := f.Pool.Config()
	cfg.MaxConns = 1
	small, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer small.Close()
	conn, err := small.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = b.build(ctx, small, &phaseRecorder{})
	conn.Release()
	if !errors.Is(err, errUseMerge) {
		t.Fatal(err)
	}
	b.tuning = tuneBuild(4 * gib)
	if err := b.build(ctx, small, &phaseRecorder{}); err != nil {
		t.Fatal(err)
	}
	f.check(t, "NOT EXISTS(TABLE osm_ways) AND (SELECT count(*)=2 FROM "+b.schema+".osm_ways)")
	if tuneBuild(gib).sessions != 1 || tuneBuild(2*gib).sessions != 2 || tuneBuild(4*gib).sessions != 3 {
		t.Error("unexpected build concurrency")
	}
	// Simulate losing the process after the build and before publication.
	small.Close()
	dropped, err := f.DropStagingSchemas(ctx)
	if err != nil || len(dropped) != 2 {
		t.Fatal(dropped, err)
	}
	f.check(t, "NOT EXISTS(TABLE osm_ways) AND to_regnamespace('"+b.schema+"') IS NULL")
}

// blockedProgress holds up the first report until release is closed.
type blockedProgress struct {
	phaseRecorder
	release chan struct{}
	values  []int64
}

func (r *blockedProgress) SetProgress(n int64) {
	if r.values = append(r.values, n); len(r.values) == 1 {
		<-r.release
	}
}

func TestFirstImportSlowProgress(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	b := f.prepare(t)
	b.tuning = tuneBuild(2 * gib)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	progress := &blockedProgress{release: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- b.build(ctx, f.Pool, progress) }()
	built := 0
	for built < len(b.tables) {
		if err := f.Pool.QueryRow(ctx, "SELECT count(*) FROM pg_tables WHERE schemaname=$1", b.schema).Scan(&built); err != nil {
			t.Errorf("%d of %d tables built while the report waits: %v", built, len(b.tables), err)
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(progress.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !slices.IsSorted(progress.values) || progress.values[len(progress.values)-1] != int64(len(b.tables)) {
		t.Fatalf("progress %v of %d tables", progress.values, len(b.tables))
	}
}

func TestMapMergeScopesStagingAccess(t *testing.T) {
	for _, name := range []string{"temporary", "existing", "rollback"} {
		t.Run(name, func(t *testing.T) { checkMapMergeAccess(t, name == "existing", name == "rollback") })
	}
}

// boundMaps opens the map pool of a server that binds its sessions.
func (f *firstFixture) boundMaps(t *testing.T, conns int32) (*pgxpool.Pool, *dbaccount.Switch) {
	t.Helper()
	return bindMaps(t, f.Pool.Config(), conns)
}

func bindMaps(t *testing.T, cfg *pgxpool.Config, conns int32) (*pgxpool.Pool, *dbaccount.Switch) {
	t.Helper()
	sw := dbaccount.NewSwitch(dbaccount.Strict)
	cfg.MaxConns = conns
	if err := sw.InstallMaps(cfg); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(dbaccount.MapStructure(t.Context()), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, sw
}

func checkMapMergeAccess(t *testing.T, existing, fail bool) {
	t.Helper()
	f := newFirstFixture(t)
	f.stage(t)
	pool, sw := f.boundMaps(t, 1)
	ctx := dbaccount.MapStructure(t.Context())
	if existing {
		f.exec(t, `DO $$ BEGIN
 EXECUTE format('GRANT USAGE ON SCHEMA staging_sample TO %I',public.skadia_db_role('sk_task_maps'));
 EXECUTE format('GRANT SELECT ON staging_sample.osm_ways TO %I',public.skadia_db_role('sk_task_maps'));
 END $$`)
	}
	p := &Pipeline{Pool: pool}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	interrupted := errors.New("stop merge")
	record := func(ctx context.Context, tx pgx.Tx) error {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT current_user=public.skadia_db_role('sk_task_maps')`).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return errors.New("wrong merge role")
		}
		if fail {
			return interrupted
		}
		return nil
	}
	merge := func() error {
		_, err := p.publishOrMerge(ctx, conn, &importBuild{staging: "staging_sample", region: "sample"}, f.job, record, &phaseRecorder{})
		return err
	}
	err = merge()
	if err == nil {
		// The second merge finds rows to compare and keeps them.
		f.exec(t, "CREATE TABLE kept AS SELECT ctid AS place, xmin AS writer FROM osm_forests")
		err = merge()
		f.check(t, "EXISTS(TABLE kept) AND NOT EXISTS(SELECT place, writer FROM kept EXCEPT SELECT ctid, xmin FROM osm_forests)")
	}
	conn.Release()
	if fail {
		if !errors.Is(err, interrupted) {
			t.Fatal(err)
		}
		f.check(t, "NOT EXISTS(TABLE osm_ways)")
	} else {
		if err != nil {
			t.Fatal(err)
		}
		f.checkRouteMembers(t)
	}
	for _, grant := range []string{`has_schema_privilege(public.skadia_db_role('sk_task_maps'),'staging_sample','USAGE')`, `has_table_privilege(public.skadia_db_role('sk_task_maps'),'staging_sample.osm_ways','SELECT')`} {
		if !existing {
			grant = "NOT " + grant
		}
		f.check(t, grant)
	}
	f.check(t, `NOT has_table_privilege(public.skadia_db_role('sk_task_maps'),'staging_sample.osm_routes','SELECT')`)
	if err := pool.Ping(dbaccount.System(t.Context(), dbaccount.Maps)); err != nil {
		t.Fatal(err)
	}
	if sw.Reports() != 0 {
		t.Fatal(sw.ReportCounts())
	}
}
