package osm

import (
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
)

// A server with a login of its own for map data imports with the real tools,
// replaces the tables, imports again into filled ones and repairs them. The
// installation stays as set up, so the next server starts without a setup.
// A program that still works as the owner can use the same tables.
func TestImportWithMapLogin(t *testing.T) {
	osmtest.RequireTools(t, "osmium", "osm2pgsql")
	dsn := testdb.EmptyDSN(t)
	owner, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	if err := migrate.RunWithServerLogins(t.Context(), owner); err != nil {
		t.Fatal(err)
	}
	f := newFirstFixtureAt(t, dsn)
	login := func(base string) *pgxpool.Config {
		role, password := dbrole.ForDatabase(base, owner.Config().ConnConfig.Database), uuid.NewString()
		f.exec(t, "ALTER ROLE "+pgx.Identifier{role}.Sanitize()+" PASSWORD '"+password+"'")
		address, err := url.Parse(dsn)
		if err != nil {
			t.Fatal("invalid test URL")
		}
		address.User = url.UserPassword(role, password)
		cfg, err := pgxpool.ParseConfig(address.String())
		if err != nil {
			t.Fatal("invalid test URL")
		}
		cfg.ConnConfig.RuntimeParams["skadia.worker_id"] = "import-worker"
		return cfg
	}
	server, err := pgxpool.NewWithConfig(t.Context(), login(dbrole.API))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	requireStart := func(step string) {
		t.Helper()
		if err := migrate.CheckServerLogin(t.Context(), server, true); err != nil {
			t.Errorf("a server does not start after %s: %v", step, err)
		}
	}
	requireStart("the setup")

	maps := login(dbrole.MapWork)
	pool, sw := bindMaps(t, maps, 4)
	work := &Pipeline{Pool: pool, DataDir: f.DataDir, DBURL: maps.ConnString(), CheckSchema: f.CheckSchema}
	ctx := dbaccount.System(t.Context(), dbaccount.Maps)
	file := writeExtractSource(t, f.DataDir, "sample", `n1 v1 t2026-01-01T00:00:00Z Tnatural=peak,name=Hill x1 y1
n2 v1 t2026-01-01T00:00:00Z T x1.1 y1
w10 v1 t2026-01-01T00:00:00Z Thighway=path Nn1,n2
r30 v1 t2026-01-01T00:00:00Z Ttype=route,route=hiking,network=nwn,name=Walk Mw10@
`)
	run := func(p *Pipeline, job string) {
		t.Helper()
		cfg := PipelineConfig{JobID: job, Categories: CategoryIDs(), LocalPBFOnly: true, SourcePath: file}
		if err := p.RunPerRegionErr(ctx, Region{ID: "sample", Label: "Sample", Continent: "test"}, cfg, &phaseRecorder{}); err != nil {
			t.Fatal(err)
		}
		if err := p.RunEnrichmentAndSplittingErr(ctx, "sample", EnrichmentOptions{NoGlobalFallback: true}, &phaseRecorder{}); err != nil {
			t.Fatal(err)
		}
		f.check(t, "(SELECT count(*)=1 AND bool_and(is_hikeroute) FROM osm_ways) AND EXISTS(TABLE osm_pois) AND NOT EXISTS(SELECT FROM pg_namespace WHERE starts_with(nspname,'staging_'))")
	}
	f.exec(t, "CREATE TABLE reference_ids AS SELECT 'osm_ways'::regclass::oid AS id")
	replaced := func(step string) {
		t.Helper()
		f.check(t, "(SELECT 'osm_ways'::regclass::oid<>id FROM reference_ids)")
		f.exec(t, "DROP TABLE reference_ids")
		requireStart(step)
		f.exec(t, "CREATE TABLE reference_ids AS SELECT 'osm_ways'::regclass::oid AS id")
	}

	run(work, f.job)
	replaced("the first import")
	run(work, f.job)
	opts := defaultRepairOptions()
	opts.forceDropRename = true
	for _, name := range importNames("") {
		if _, _, err := repairCorruptedTableWith(ctx, pool, name, opts); err != nil {
			t.Fatalf("repair %s: %v", name, err)
		}
	}
	replaced("the repair")
	if sw.Reports() != 0 {
		t.Error(sw.ReportCounts())
	}

	if err := f.ClearRegionData(ctx, "sample", ""); err != nil {
		t.Fatal(err)
	}
	run(f.Pipeline, f.job)
	var owns string
	if err := owner.QueryRow(t.Context(), "SELECT string_agg(DISTINCT relowner::regrole::text,',') FROM pg_class WHERE oid=ANY($1::text[]::regclass[])", importNames("")).Scan(&owns); err != nil ||
		owns != maps.ConnConfig.User {
		t.Errorf("owner of the tables after an import by the owner: %s, %v", owns, err)
	}
	replaced("an import by the owner")
	f.exec(t, "DROP TABLE reference_ids")
	if err := migrate.RunWithServerLogins(t.Context(), owner); err != nil {
		t.Fatal(err)
	}
	requireStart("a further setup")
}
