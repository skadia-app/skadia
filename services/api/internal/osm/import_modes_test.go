package osm

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
)

// Two parts of a rectangle exercise the real extract, filter and both
// importer modes. Keep both staging schemas until every row is compared.
func TestRectangleStagingModes(t *testing.T) {
	_, osmiumErr := exec.LookPath("osmium")
	_, importerErr := exec.LookPath("osm2pgsql")
	if osmiumErr != nil || importerErr != nil || !canLimitData() {
		osmtest.SkipOrFail(t, "requires osmium, osm2pgsql, prlimit and enforced RLIMIT_DATA")
	}
	ctx := t.Context()
	dir := t.TempDir()
	p := Pipeline{DataDir: dir, Pool: testdb.Open(t), DBURL: testdb.RequireSafeDSN(t)}
	a := writeExtractSource(t, dir, "west", `n1 v1 t2026-01-01T00:00:00Z T x1 y1
n2 v1 t2026-01-01T00:00:00Z T x1.1 y1
w10 v1 t2026-01-01T00:00:00Z Thighway=path,route=ferry Nn1,n2
`)
	b := writeExtractSource(t, dir, "east", `n3 v1 t2026-01-01T00:00:00Z T x1.3 y1
n4 v1 t2026-01-01T00:00:00Z T x1.4 y1
n5 v1 t2026-01-01T00:00:00Z T x1.4 y1.1
w11 v1 t2026-01-01T00:00:00Z Tamenity=parking Nn3,n4,n5,n3
`)
	extract := filepath.Join(dir, "rectangle.osm.pbf")
	box := ExtractBBox{MinLon: 0.9, MinLat: 0.9, MaxLon: 1.5, MaxLat: 1.2}
	if err := BuildExtract(ctx, dir, box, []ExtractSource{{Path: a}, {Path: b}}, extract, nil); err != nil {
		t.Fatal(err)
	}
	filtered, _, err := OsmiumPreprocess(ctx, dir, []string{extract}, nopProgress{})
	if err != nil {
		t.Fatal(err)
	}
	lua := filepath.Join(dir, "import.lua")
	if err := os.WriteFile(lua, LuaScript, 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"ram", "slim"} {
		id := "rectangle_" + mode
		schema := stageFile(t, p, id, filtered, lua, mode == "ram")
		var indexes int
		if err := p.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname=$1 AND tablename LIKE 'osm\_%'`, schema).Scan(&indexes); err != nil || indexes != 0 {
			t.Fatalf("indexes=%d err=%v", indexes, err)
		}
		checkRectangleMerge(t, p, schema, id)
	}
	rows, err := p.Pool.Query(ctx, `SELECT table_name FROM information_schema.tables
		WHERE table_schema='staging_rectangle_ram' AND table_name LIKE 'osm\_%'
		UNION SELECT table_name FROM information_schema.tables
		WHERE table_schema='staging_rectangle_slim' AND table_name LIKE 'osm\_%'`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	osmtest.CheckImportTables(t, tables, "osm_way_regions", "osm_route_regions")
	for _, table := range tables {
		query := fmt.Sprintf(`SELECT EXISTS(
			(TABLE staging_rectangle_slim.%[1]s EXCEPT ALL TABLE staging_rectangle_ram.%[1]s)
			UNION ALL (TABLE staging_rectangle_ram.%[1]s EXCEPT ALL TABLE staging_rectangle_slim.%[1]s))`, table)
		var different bool
		if err := p.Pool.QueryRow(ctx, query).Scan(&different); err != nil || different {
			t.Errorf("%s: differences=%v err=%v", table, different, err)
		}
	}
	t.Run("fallback", func(t *testing.T) { checkLimitedRetry(t, p, filtered) })
}

// stageFile reads a file into a new staging schema of the region, in memory
// or through the database.
func stageFile(t *testing.T, p Pipeline, id, filtered, lua string, ram bool) string {
	t.Helper()
	ctx := t.Context()
	schema, err := StagingSchema(id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.DropStagingSchema(context.Background(), id) })
	r := &capturingReporter{PhaseReporter: &processPhaseRecorder{}}
	if !p.prepareStaging(ctx, id, schema, r) {
		t.Fatal(r.message)
	}
	plan := importMemory{cacheMB: 256}
	if ram {
		plan.dataLimit = 1280 * mib
	}
	result := p.importAttempt(ctx, schema, filtered, lua, p.importEnvironment(PipelineConfig{}, readPGSettings(ctx, p.Pool)), plan, r, nil)
	if result.err != nil {
		t.Fatalf("ram=%t: %v %s", ram, result.err, result.tail())
	}
	return schema
}

// Reading the same file again, also in the other mode, changes no row.
func TestUpdateSameFile(t *testing.T) {
	osmtest.RequireTools(t, "osmium", "osm2pgsql")
	if !canLimitData() {
		osmtest.SkipOrFail(t, "requires prlimit and enforced RLIMIT_DATA")
	}
	f := newFirstFixture(t)
	file := writeExtractSource(t, f.DataDir, "sample", `n1 v1 t2026-01-01T00:00:00Z Tnatural=peak,name=Hill,ele=812.3 x1 y1
n2 v1 t2026-01-01T00:00:00Z T x1.1 y1
n3 v1 t2026-01-01T00:00:00Z Tsport=climbing;swimming,name=Hall x1.4 y1.1
n4 v1 t2026-01-01T00:00:00Z T x1.4 y1
w10 v1 t2026-01-01T00:00:00Z Thighway=path Nn1,n2
w11 v1 t2026-01-01T00:00:00Z Tlanduse=forest Nn2,n3,n4,n2
w12 v1 t2026-01-01T00:00:00Z Tnatural=glacier,name=Ice Nn2,n4,n3,n2
w13 v1 t2026-01-01T00:00:00Z Taerialway=gondola,name=Lift Nn1,n3
w14 v1 t2026-01-01T00:00:00Z Tpiste:type=downhill,piste:difficulty=easy,name=Run Nn3,n1
w15 v1 t2026-01-01T00:00:00Z Trailway=rail Nn1,n4
r30 v1 t2026-01-01T00:00:00Z Ttype=route,route=hiking,network=nwn,name=Walk,distance=12.3 Mw10@
r31 v1 t2026-01-01T00:00:00Z Ttype=boundary,boundary=administrative,admin_level=2,name=Island,ISO3166-1=ZZ Mw11@outer
`)
	lua := filepath.Join(f.DataDir, "import.lua")
	if err := os.WriteFile(lua, LuaScript, 0600); err != nil {
		t.Fatal(err)
	}
	for i, ram := range []bool{true, true, false, false, true} {
		schema := stageFile(t, *f.Pipeline, "sample", file, lua, ram)
		u, err := updateRegion(t.Context(), f.publisher, "sample", schema, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		f.finalizeRegionImport(t.Context(), "sample", nopProgress{})
		filled := 0
		for _, table := range osmtables.All() {
			c := u.count(table.Name)
			if c.unchanged+c.inserted > 0 {
				filled++
			}
			if i > 0 && table.Region != osmtables.ViaJunction && table.Owned != "osm_ways" && c.deleted+c.inserted > 0 {
				t.Errorf("run %d, ram=%t: %s %+v", i, ram, table.Name, *c)
			}
		}
		if filled < 11 {
			t.Fatalf("only %d tables have rows", filled)
		}
	}
}

func checkLimitedRetry(t *testing.T, p Pipeline, filtered string) {
	const id = "rectangle_retry"
	schema, err := StagingSchema(id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.DropStagingSchema(context.Background(), id) })
	r := &capturingReporter{PhaseReporter: &processPhaseRecorder{}}
	if !p.prepareStaging(t.Context(), id, schema, r) {
		t.Fatal(r.message)
	}
	// Force allocation failure inside the importer only after verifying
	// both limits. The second invocation must see the first one's marker.
	const probe = `
local limits = assert(io.open('/proc/self/limits','r')):read('*a')
local marker = os.getenv('OSM_TEST_MARKER')
if limits:match('Max data size%s+268435456%s+268435456') then
    assert(io.open(marker, 'w')):close()
    error(#string.rep('x', 257 * 1024 * 1024))
end
assert(io.open(marker, 'r')):close()
`
	t.Setenv("OSM_TEST_MARKER", filepath.Join(p.DataDir, "limited"))
	lua := filepath.Join(p.DataDir, "retry.lua")
	if err := os.WriteFile(lua, append([]byte(probe), LuaScript...), 0600); err != nil {
		t.Fatal(err)
	}
	plan := importMemory{dataLimit: 256 * mib, cacheMB: 256}
	if _, ok := p.runStagingPlan(t.Context(), id, PipelineConfig{}, schema, filtered, lua, plan, r); !ok || r.failed {
		t.Fatal(r.message)
	}
	checkRectangleMerge(t, p, schema, id)
}

func checkRectangleMerge(t *testing.T, p Pipeline, schema, id string) {
	t.Helper()
	ctx := t.Context()
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := (&regionUpdate{region: id, staging: schema}).load(ctx, tx); err != nil {
		t.Fatal(err)
	}
	var ferry, outline bool
	if err := tx.QueryRow(ctx, `SELECT
		(SELECT count(*)=1 AND bool_and(highway='ferry') FROM osm_ways WHERE osm_id=10),
		(SELECT count(*)=1 AND bool_and(ST_Dimension(geom)=2) FROM osm_pois WHERE osm_id=11 AND source_region=$1)`, id).Scan(&ferry, &outline); err != nil || !ferry || !outline {
		t.Fatalf("%s: ferry=%v outline=%v err=%v", id, ferry, outline, err)
	}
}
