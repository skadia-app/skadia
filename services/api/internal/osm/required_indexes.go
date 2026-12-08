package osm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Required indexes of the OSM tables.
//
// Several paths replace an OSM table and with it every index on it:
// osm2pgsql in create mode on the public schema (scripts/import-osm.sh and
// the legacy Pipeline.Run) and the DROP + RENAME fallback of
// repairCorruptedTable. The migrations created the indexes once and do not
// run again, so a replaced table stays without them until someone notices
// slow queries. requiredIndexes is the one list of the indexes the
// application's queries rely on; EnsureRequiredIndexes and the import paths
// restore missing entries from it.
//
// An entry is satisfied by any valid index on its table with the same
// definition, whatever its name: databases that were imported with
// osm2pgsql in create mode carry osm2pgsql's own geometry index names
// (osm_ways_geom_idx), freshly migrated ones the migration names
// (idx_osm_ways_geom). Name gives the name of an index that has to be
// created. Storage parameters (osm2pgsql builds its geometry indexes WITH
// (fillfactor = 100)) are not part of the comparison.

// RequiredIndex is one index an OSM table needs.
type RequiredIndex struct {
	// Name is the index name used when the index is created.
	Name string
	// Table is the indexed table, without schema.
	Table string
	// Unique marks a unique index.
	Unique bool
	// Body is the part of the definition after "ON <schema>.<table> " in
	// exactly the form pg_get_indexdef prints it, for example
	// "USING gist (geom)" or "USING btree (osm_id)". Equivalent indexes are
	// found by comparing it with pg_get_indexdef of the existing indexes, so
	// it must keep PostgreSQL's canonical spelling (casts, parentheses,
	// lower-case access method).
	Body string
}

// requiredIndexes lists the indexes the application's queries rely on.
// Indexes on osm_ways.forest_pct and osm_ways.traffic_class are left out on
// purpose: no query filters by these columns.
var requiredIndexes = []RequiredIndex{
	// osm_ways: geometry (routing graph tiles, enrichment), unique osm_id
	// (ON CONFLICT (osm_id) of the region merge), way_id (enrichment
	// updates), name trigram (street search, similar names), lower-case
	// name (street search, exact and prefix matches).
	{Name: "osm_ways_geom_idx", Table: "osm_ways", Body: "USING gist (geom)"},
	{Name: "idx_osm_ways_osm_id", Table: "osm_ways", Unique: true, Body: "USING btree (osm_id)"},
	{Name: "idx_osm_ways_way_id", Table: "osm_ways", Body: "USING btree (way_id)"},
	{Name: "idx_osm_ways_name_trgm", Table: "osm_ways", Body: "USING gin (name gin_trgm_ops) WHERE (name IS NOT NULL)"},
	{Name: "idx_osm_ways_name_lower", Table: "osm_ways", Body: `USING btree (lower(name) COLLATE "C", name, osm_id) WHERE (name IS NOT NULL)`},

	// osm_pois: geometry, per-category partial geometry indexes (category
	// filtered spatial lookups), category, osm_id ((osm_type, osm_id) joins
	// of summit tiles and the summit collection), name trigram (summit and
	// amenity search), lower-case place name (place search, exact and
	// prefix matches), place name trigram (place search, similar names),
	// source_region (region removal).
	{Name: "idx_osm_pois_geom", Table: "osm_pois", Body: "USING gist (geom)"},
	{Name: "idx_osm_pois_summit", Table: "osm_pois", Body: "USING gist (geom) WHERE (category = 'summit'::text)"},
	{Name: "idx_osm_pois_pass", Table: "osm_pois", Body: "USING gist (geom) WHERE (category = 'pass'::text)"},
	{Name: "idx_osm_pois_settlement", Table: "osm_pois", Body: "USING gist (geom) WHERE (category = 'settlement'::text)"},
	{Name: "idx_osm_pois_gastronomy", Table: "osm_pois", Body: "USING gist (geom) WHERE (category = 'gastronomy'::text)"},
	{Name: "idx_osm_pois_accommodation", Table: "osm_pois", Body: "USING gist (geom) WHERE (category = 'accommodation'::text)"},
	{Name: "idx_osm_pois_shelter", Table: "osm_pois", Body: "USING gist (geom) WHERE (category = 'shelter'::text)"},
	{Name: "idx_osm_pois_water_supply", Table: "osm_pois", Body: "USING gist (geom) WHERE (category = 'water_supply'::text)"},
	{Name: "idx_osm_pois_transport", Table: "osm_pois", Body: "USING gist (geom) WHERE (category = 'transport'::text)"},
	{Name: "idx_osm_pois_parking", Table: "osm_pois", Body: "USING gist (geom) WHERE (category = 'parking'::text)"},
	{Name: "idx_osm_pois_viewpoint", Table: "osm_pois", Body: "USING gist (geom) WHERE (category = 'viewpoint'::text)"},
	{Name: "idx_osm_pois_shop", Table: "osm_pois", Body: "USING gist (geom) WHERE (category = 'shop'::text)"},
	{Name: "idx_osm_pois_barrier", Table: "osm_pois", Body: "USING gist (geom) WHERE (category = 'barrier'::text)"},
	{Name: "idx_osm_pois_category", Table: "osm_pois", Body: "USING btree (category)"},
	{Name: "idx_osm_pois_osm_id", Table: "osm_pois", Body: "USING btree (osm_id)"},
	{Name: "idx_osm_pois_name_trgm", Table: "osm_pois", Body: "USING gin (name gin_trgm_ops) WHERE (name IS NOT NULL)"},
	{Name: "idx_osm_pois_place_name_lower", Table: "osm_pois", Body: `USING btree (lower(name) COLLATE "C", name, osm_id) WHERE ((name IS NOT NULL) AND (category = ANY (ARRAY['settlement'::text, 'summit'::text, 'pass'::text])))`},
	{Name: "idx_osm_pois_place_name_trgm", Table: "osm_pois", Body: `USING gin (name gin_trgm_ops) WHERE ((name IS NOT NULL) AND (category = ANY (ARRAY['settlement'::text, 'summit'::text, 'pass'::text])))`},
	{Name: "idx_osm_pois_region", Table: "osm_pois", Body: "USING btree (source_region)"},

	// osm_boundaries: geometry, municipality lookups (admin_level 8),
	// geography, osm_id, source_region.
	{Name: "idx_osm_boundaries_geom", Table: "osm_boundaries", Body: "USING gist (geom)"},
	{Name: "idx_osm_boundaries_admin8", Table: "osm_boundaries", Body: "USING gist (geom) WHERE ((admin_level = 8) AND (boundary_type = 'administrative'::text))"},
	{Name: "osm_boundaries_geog_idx", Table: "osm_boundaries", Body: "USING gist (((geom)::geography))"},
	{Name: "idx_osm_boundaries_osm_id", Table: "osm_boundaries", Body: "USING btree (osm_id)"},
	{Name: "idx_osm_boundaries_region", Table: "osm_boundaries", Body: "USING btree (source_region)"},

	{Name: "osm_forests_geom_idx", Table: "osm_forests", Body: "USING gist (geom)"},
	{Name: "idx_osm_forests_osm_id", Table: "osm_forests", Body: "USING btree (osm_id)"},
	{Name: "idx_osm_forests_region", Table: "osm_forests", Body: "USING btree (source_region)"},

	{Name: "osm_glaciers_geom_idx", Table: "osm_glaciers", Body: "USING gist (geom)"},
	{Name: "idx_osm_glaciers_region", Table: "osm_glaciers", Body: "USING btree (source_region)"},

	{Name: "idx_osm_landuse_geom", Table: "osm_landuse", Body: "USING gist (geom)"},
	{Name: "idx_osm_landuse_coverage_geom", Table: "osm_landuse", Body: "USING gist (geom) WHERE (landuse = ANY (ARRAY['farmland'::text, 'residential'::text, 'industrial'::text, 'commercial'::text, 'quarry'::text, 'military'::text, 'landfill'::text]))"},
	{Name: "idx_osm_landuse_type", Table: "osm_landuse", Body: "USING btree (landuse)"},
	{Name: "idx_osm_landuse_region", Table: "osm_landuse", Body: "USING btree (source_region)"},

	{Name: "osm_lifts_geom_idx", Table: "osm_lifts", Body: "USING gist (geom)"},
	{Name: "osm_lifts_geog_idx", Table: "osm_lifts", Body: "USING gist (((geom)::geography))"},
	{Name: "osm_lifts_osm_id_idx", Table: "osm_lifts", Body: "USING btree (osm_id)"},
	{Name: "idx_osm_lifts_region", Table: "osm_lifts", Body: "USING btree (source_region)"},

	{Name: "idx_osm_piste_areas_geom", Table: "osm_piste_areas", Body: "USING gist (geom)"},
	{Name: "idx_osm_piste_areas_region", Table: "osm_piste_areas", Body: "USING btree (source_region)"},

	{Name: "osm_pistes_geom_idx", Table: "osm_pistes", Body: "USING gist (geom)"},
	{Name: "idx_osm_pistes_region", Table: "osm_pistes", Body: "USING btree (source_region)"},

	{Name: "idx_osm_railways_geom", Table: "osm_railways", Body: "USING gist (geom)"},
	{Name: "idx_osm_railways_region", Table: "osm_railways", Body: "USING btree (source_region)"},

	{Name: "osm_routes_geom_idx", Table: "osm_routes", Body: "USING gist (geom)"},
	{Name: "osm_routes_geog_idx", Table: "osm_routes", Body: "USING gist (((geom)::geography))"},
	{Name: "idx_osm_routes_osm_id", Table: "osm_routes", Body: "USING btree (osm_id)"},

	{Name: "osm_waters_geom_idx", Table: "osm_waters", Body: "USING gist (geom)"},
	{Name: "osm_waters_geog_idx", Table: "osm_waters", Body: "USING gist (((geom)::geography))"},
	{Name: "idx_osm_waters_osm_id", Table: "osm_waters", Body: "USING btree (osm_id)"},
	{Name: "idx_osm_waters_region", Table: "osm_waters", Body: "USING btree (source_region)"},

	{Name: "osm_waterways_geom_idx", Table: "osm_waterways", Body: "USING gist (geom)"},
	{Name: "osm_waterways_geog_idx", Table: "osm_waterways", Body: "USING gist (((geom)::geography))"},
	{Name: "idx_osm_waterways_osm_id", Table: "osm_waterways", Body: "USING btree (osm_id)"},
	{Name: "idx_osm_waterways_region", Table: "osm_waterways", Body: "USING btree (source_region)"},

	{Name: "osm_wetlands_geom_idx", Table: "osm_wetlands", Body: "USING gist (geom)"},
	{Name: "idx_osm_wetlands_region", Table: "osm_wetlands", Body: "USING btree (source_region)"},

	// Route membership and region ownership: region removal and the
	// region merge read and delete through these. The unique (osm_id,
	// region_id) indexes back the primary keys of the junction tables and
	// the ON CONFLICT of the merge; a table rebuilt by the repair fallback
	// gets them back as unique indexes.
	{Name: "idx_osm_route_way_members_route", Table: "osm_route_way_members", Body: "USING btree (route_osm_id)"},
	{Name: "idx_osm_route_way_members_way", Table: "osm_route_way_members", Body: "USING btree (way_osm_id)"},
	{Name: "osm_way_regions_pkey", Table: "osm_way_regions", Unique: true, Body: "USING btree (osm_id, region_id)"},
	{Name: "idx_osm_way_regions_region", Table: "osm_way_regions", Body: "USING btree (region_id)"},
	{Name: "osm_route_regions_pkey", Table: "osm_route_regions", Unique: true, Body: "USING btree (osm_id, region_id)"},
	{Name: "idx_osm_route_regions_region", Table: "osm_route_regions", Body: "USING btree (region_id)"},

	// Country boundary lookup index (see country_boundary_index.go).
	{Name: "idx_osm_country_boundary_edges_geom", Table: "osm_country_boundary_edges", Body: "USING gist (geom)"},
	{Name: "idx_osm_country_boundary_edges_boundary", Table: "osm_country_boundary_edges", Body: "USING btree (boundary_id)"},
	{Name: "idx_osm_country_boundary_cells_geom", Table: "osm_country_boundary_cells", Body: "USING gist (geom)"},
	{Name: "idx_osm_country_boundary_cells_boundary", Table: "osm_country_boundary_cells", Body: "USING btree (boundary_id)"},
}

// RequiredIndexes returns a copy of the required OSM index list.
func RequiredIndexes() []RequiredIndex {
	return append([]RequiredIndex(nil), requiredIndexes...)
}

// requiredIndexesFor returns the entries of table, in list order.
func requiredIndexesFor(entries []RequiredIndex, table string) []RequiredIndex {
	var out []RequiredIndex
	for _, ix := range entries {
		if ix.Table == table {
			out = append(out, ix)
		}
	}
	return out
}

// CreateSQL returns the CREATE INDEX statement of the entry for the table
// in schema. With concurrently the statement builds the index without
// blocking writes; it must then run outside any transaction block.
func (ix RequiredIndex) CreateSQL(schema string, concurrently bool) string {
	var sb strings.Builder
	sb.WriteString("CREATE ")
	if ix.Unique {
		sb.WriteString("UNIQUE ")
	}
	sb.WriteString("INDEX ")
	if concurrently {
		sb.WriteString("CONCURRENTLY ")
	}
	sb.WriteString("IF NOT EXISTS ")
	sb.WriteString(ix.Name)
	sb.WriteString(" ON ")
	sb.WriteString(schema)
	sb.WriteString(".")
	sb.WriteString(ix.Table)
	sb.WriteString(" ")
	sb.WriteString(ix.Body)
	return sb.String()
}

// indexBodySQL renders an SQL expression that yields the definition body of
// the index with OID expression oid in the form RequiredIndex.Body uses:
// pg_get_indexdef without "CREATE [UNIQUE] INDEX <name> ON [ONLY] <table> "
// and without storage parameters.
func indexBodySQL(oid string) string {
	return `regexp_replace(regexp_replace(pg_get_indexdef(` + oid + `), ` +
		`'^CREATE (UNIQUE )?INDEX \S+ ON (ONLY )?\S+ ', ''), ` +
		`' WITH \([^)]*\)', '')`
}

// notRequiredMigrationIndexes lists the indexes the migrations create on
// OSM tables that requiredIndexes deliberately leaves out, with the reason.
// The maintenance does not restore them after a table was replaced. A test
// fails for every index of a freshly migrated database that is in neither
// list, so a new migration index needs a decision here.
var notRequiredMigrationIndexes = map[string]string{
	"idx_osm_ways_forest_pct":    "excluded by decision: no query filters by forest_pct",
	"idx_osm_ways_traffic_class": "excluded by decision: no query filters by traffic_class",
	// Created for the pgRouting trails table (000129, renamed in 000151);
	// pgRouting is gone since 000191. The routing graph builder scans
	// osm_ways in full (routing/graph/builder.go, tilebuilder.go); the other
	// highway filters (osm/enrichment.go noise and density steps,
	// agent/tools/geo.go) are driven by bounding boxes or distances and use
	// the geometry index.
	"idx_osm_ways_highway":                 "left over from the removed pgRouting trails table; highway filters are spatially driven",
	"idx_osm_ways_highway_name":            "address search (000155): no query filters highway together with name; street search uses idx_osm_ways_name_trgm",
	"idx_osm_boundaries_admin":             "superseded by the partial idx_osm_boundaries_admin8 (000200); admin_level = 2 lookups combine with a geom && filter",
	"idx_osm_boundaries_type":              "superseded by the partial idx_osm_boundaries_admin8 (000200)",
	"idx_osm_routes_route":                 "no query filters on route alone",
	"idx_osm_routes_network":               "no query filters on network",
	"idx_osm_pistes_type":                  "no query filters on piste_type",
	"osm_trails_pkey":                      "primary key on id of the migration-created table; osm2pgsql tables have no id key and no query looks rows up by id",
	"osm_glaciers_pkey":                    "primary key on id; see osm_trails_pkey",
	"osm_landuse_pkey":                     "primary key on id; see osm_trails_pkey",
	"osm_lifts_pkey":                       "primary key on id; see osm_trails_pkey",
	"osm_piste_areas_pkey":                 "primary key on id; see osm_trails_pkey",
	"osm_pistes_pkey":                      "primary key on id; see osm_trails_pkey",
	"osm_pois_pkey":                        "primary key on id; see osm_trails_pkey",
	"osm_railways_pkey":                    "primary key on id; see osm_trails_pkey",
	"osm_routes_pkey":                      "primary key on id; see osm_trails_pkey",
	"osm_wetlands_pkey":                    "primary key on id; see osm_trails_pkey",
	"osm_import_regions_pkey":              "primary key of a bookkeeping table no import or repair replaces",
	"osm_country_boundary_sources_pkey":    "primary key of a derived table no import or repair replaces",
	"osm_country_boundary_sources_row_key": "unique key of a derived table no import or repair replaces",
}

// OSMRequiredIndexesLockKey serializes the maintenance of the required OSM
// indexes across processes (session-level advisory lock). It is listed in
// the database package's lock registry as LockOSMRequiredIndexes.
// scripts/import-osm.sh holds it during its osm2pgsql load. The tests use
// 0x6669747069705f7f.
const OSMRequiredIndexesLockKey int64 = 0x6669747069705f41

// IndexAction is what the maintenance did with one required index.
type IndexAction string

const (
	IndexPresent         IndexAction = "present"          // an equivalent valid index exists
	IndexCreated         IndexAction = "created"          // the index was missing and was built
	IndexRebuilt         IndexAction = "rebuilt"          // an invalid index of that name was dropped and built again
	IndexTableMissing    IndexAction = "table_missing"    // the table does not exist
	IndexColumnMissing   IndexAction = "column_missing"   // a column, type or operator class of the definition does not exist
	IndexNameConflict    IndexAction = "name_conflict"    // the name belongs to another relation or definition
	IndexUniqueViolation IndexAction = "unique_violation" // the table holds duplicates for a unique index
	IndexFailed          IndexAction = "failed"           // building the index failed
)

// Failed reports whether the result needs an operator: builds that failed,
// names taken by something else, and unique indexes over duplicates.
// Missing tables and columns do not count; an older or partial schema
// simply has nothing to index there.
func (r IndexEnsureResult) Failed() bool {
	return r.Actions[IndexFailed] > 0 || r.Actions[IndexNameConflict] > 0 || r.Actions[IndexUniqueViolation] > 0
}

// IndexEnsureResult reports one maintenance run.
type IndexEnsureResult struct {
	// Skipped is set when the run stopped without finishing: another
	// process holds the maintenance lock ("locked"), a region import is
	// running or started during the run ("import_running"), or the schema
	// is not at the version of this binary ("schema_outdated").
	Skipped string
	Actions map[IndexAction]int
	// Unresolved maps the entries that need an operator (failed,
	// name_conflict, unique_violation) to their action.
	Unresolved map[string]IndexAction
}

func (r *IndexEnsureResult) count(ix RequiredIndex, a IndexAction) {
	if r.Actions == nil {
		r.Actions = make(map[IndexAction]int)
	}
	r.Actions[a]++
	switch a {
	case IndexFailed, IndexNameConflict, IndexUniqueViolation:
		if r.Unresolved == nil {
			r.Unresolved = make(map[string]IndexAction)
		}
		r.Unresolved[ix.Name] = a
	}
}

// indexExecer is the part of pgxpool.Pool and pgxpool.Conn the maintenance
// uses.
type indexExecer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ensureConfig selects what ensureRequiredIndexes works on. Tests point it
// at their own schema, entries and lock key.
type ensureConfig struct {
	schema  string
	entries []RequiredIndex
	lockKey int64
}

func defaultEnsureConfig() ensureConfig {
	return ensureConfig{schema: "public", entries: requiredIndexes, lockKey: OSMRequiredIndexesLockKey}
}

// errImportRunning stops a maintenance run when a region import started.
var errImportRunning = errors.New("region import running")

// indexBuildHook, when set by tests, runs right before each build.
var indexBuildHook func(ix RequiredIndex)

// tableMemo remembers per process and per index a fact about the table as
// it was, identified by its relfilenode: a TRUNCATE, a create-mode import
// or the repair fallback give the table a new one, and with it a new try.
type tableMemo struct {
	mu sync.Mutex
	m  map[string]uint32
}

func (t *tableMemo) has(key string, filenode uint32) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.m[key]
	return ok && v == filenode
}

func (t *tableMemo) set(key string, filenode uint32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil {
		t.m = make(map[string]uint32)
	}
	t.m[key] = filenode
}

func (t *tableMemo) clear(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.m, key)
}

var (
	// uniqueViolations holds unique entries whose build met duplicates;
	// they are not built again until the table is replaced or the API
	// restarts (a full unique build over osm_ways takes minutes).
	uniqueViolations tableMemo
	// loggedOnce keeps repeated notes (missing column, invalid equivalent
	// index) to one log line per table version.
	loggedOnce tableMemo
)

// EnsureRequiredIndexes builds every required OSM index that is missing in
// the public schema and rebuilds the ones a failed concurrent build left
// invalid. Indexes are built with CREATE INDEX CONCURRENTLY, so reads and
// writes on the tables go on meanwhile; a run on a complete database only
// reads the catalog. The first run after a table was replaced is expensive:
// each missing index costs a full scan of its table (minutes for the
// trigram and geometry indexes of osm_ways on a continent-sized import),
// with the I/O and maintenance_work_mem that brings.
//
// Only one process runs it at a time (session-level advisory lock on a
// dedicated connection). The run is skipped when the lock is held (another
// process, or scripts/import-osm.sh during its load) or a region import is
// running, and it stops before the next build when an import starts.
// Problems of single indexes are logged and counted; an error is returned
// only when the run had to stop (connection loss, cancellation, server
// shutdown), and the caller should try again later.
func EnsureRequiredIndexes(ctx context.Context, pool *pgxpool.Pool) (IndexEnsureResult, error) {
	return ensureRequiredIndexes(ctx, pool, defaultEnsureConfig())
}

func ensureRequiredIndexes(ctx context.Context, pool *pgxpool.Pool, cfg ensureConfig) (IndexEnsureResult, error) {
	var res IndexEnsureResult
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return res, fmt.Errorf("acquire connection: %w", err)
	}
	defer conn.Release()

	var acquired bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, cfg.lockKey).Scan(&acquired); err != nil {
		closeConn(conn)
		return res, fmt.Errorf("lock osm index maintenance: %w", err)
	}
	if !acquired {
		res.Skipped = "locked"
		return res, nil
	}
	defer unlockIndexMaintenance(conn, cfg.lockKey)

	resetSession, err := prepareIndexSession(ctx, conn)
	if err != nil {
		return res, err
	}
	defer resetSession()

	// CREATE INDEX CONCURRENTLY takes a lock that also blocks the ANALYZE
	// and repair steps of an import; leave the tables to a running import.
	importCheck := func(ctx context.Context) error {
		running, err := regionImportRunning(ctx, conn)
		if err != nil {
			return err
		}
		if running {
			return errImportRunning
		}
		return nil
	}
	if err := importCheck(ctx); err != nil {
		if errors.Is(err, errImportRunning) {
			res.Skipped = "import_running"
			return res, nil
		}
		return res, err
	}

	for _, ix := range cfg.entries {
		action, err := ensureIndex(ctx, conn, cfg.schema, ix, true, importCheck)
		if errors.Is(err, errImportRunning) {
			slog.Info("osm indexes: region import started, stopping the run", "index", ix.Name)
			res.Skipped = "import_running"
			return res, nil
		}
		if err != nil {
			return res, err
		}
		res.count(ix, action)
	}
	return res, nil
}

// prepareIndexSession readies conn for index builds: no statement timeout
// (a build over osm_ways runs for minutes), and a search path of public plus
// the schemas of the postgis and pg_trgm extensions. Index definitions name
// geometry types and operator classes unqualified, as the migrations do:
// pg_get_indexdef qualifies names that are not on the search path, which
// would make equivalent indexes look different, and CREATE INDEX needs them
// resolvable. The returned function restores the session defaults before
// the connection goes back to the pool; if that fails it closes the
// connection.
func prepareIndexSession(ctx context.Context, conn *pgxpool.Conn) (func(), error) {
	var path string
	if err := conn.QueryRow(ctx, indexSearchPathSQL).Scan(&path); err != nil {
		return func() {}, fmt.Errorf("read extension schemas: %w", err)
	}
	reset := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(ctx, `RESET search_path`); err != nil {
			slog.Warn("osm indexes: resetting the session failed; closing the connection", "error", err)
			closeConn(conn)
			return
		}
		if _, err := conn.Exec(ctx, `RESET statement_timeout`); err != nil {
			slog.Warn("osm indexes: resetting the session failed; closing the connection", "error", err)
			closeConn(conn)
		}
	}
	if _, err := conn.Exec(ctx, `SELECT set_config('search_path', $1, false), set_config('statement_timeout', '0', false)`, path); err != nil {
		reset()
		return func() {}, fmt.Errorf("prepare index session: %w", err)
	}
	return reset, nil
}

// indexSearchPathSQL yields the search path prepareIndexSession sets; the
// generated script sets the same.
const indexSearchPathSQL = `SELECT concat_ws(', ', 'public', (
	SELECT string_agg(DISTINCT quote_ident(n.nspname), ', ')
	FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
	WHERE e.extname IN ('postgis', 'pg_trgm') AND n.nspname <> 'public'))`

// ensureTableIndexes builds the missing required indexes of tables with
// plain (non-concurrent) CREATE INDEX on up to parallel connections of pool,
// each prepared with prepareIndexSession. Plain builds block writes on the
// table while they run and are faster; the import and repair paths use them
// on tables they have just rebuilt. The caller keeps the maintenance run
// away (maintenance lock) where that matters.
func ensureTableIndexes(ctx context.Context, pool *pgxpool.Pool, schema string, entries []RequiredIndex, tables []string, parallel int) IndexEnsureResult {
	var todo []RequiredIndex
	for _, table := range tables {
		todo = append(todo, requiredIndexesFor(entries, table)...)
	}
	parallel = max(1, min(parallel, len(todo)))
	work := make(chan RequiredIndex)
	var res IndexEnsureResult
	var mu sync.Mutex
	record := func(ix RequiredIndex, a IndexAction) {
		mu.Lock()
		res.count(ix, a)
		mu.Unlock()
	}
	var wg sync.WaitGroup
	for range parallel {
		wg.Go(func() {
			conn, err := pool.Acquire(ctx)
			var reset func()
			if err == nil {
				reset, err = prepareIndexSession(ctx, conn)
			}
			if err != nil {
				slog.Warn("osm indexes: no connection for index builds", "error", err)
				for ix := range work {
					record(ix, IndexFailed)
				}
				if conn != nil {
					conn.Release()
				}
				return
			}
			defer conn.Release()
			defer reset()
			for ix := range work {
				a, err := ensureIndex(ctx, conn, schema, ix, false, nil)
				if err != nil {
					slog.Warn("osm indexes: index step failed", "index", ix.Name, "error", err)
					a = IndexFailed
				}
				record(ix, a)
			}
		})
	}
	for _, ix := range todo {
		if ctx.Err() != nil {
			record(ix, IndexFailed)
			continue
		}
		work <- ix
	}
	close(work)
	wg.Wait()
	return res
}

// existingIndex is an index found on the entry's table or under its name.
type existingIndex struct {
	name   string
	valid  bool
	unique bool
	body   string
}

// satisfies tells whether ex serves the entry: a valid index with the same
// definition. A unique index also serves a non-unique entry.
func (ex existingIndex) satisfies(ix RequiredIndex) bool {
	return ex.valid && ex.body == ix.Body && (ex.unique || !ix.Unique)
}

// ensureIndex brings one required index into place and logs what it did.
// beforeBuild, if set, runs before anything is dropped or built and can
// stop the run. A non-nil error means the run has to stop (lost connection,
// cancellation, beforeBuild); everything else is an action.
func ensureIndex(ctx context.Context, db indexExecer, schema string, ix RequiredIndex, concurrently bool,
	beforeBuild func(context.Context) error) (IndexAction, error) {
	log := slog.With("index", ix.Name, "table", schema+"."+ix.Table)
	key := schema + "." + ix.Name

	var filenode *uint32
	if err := db.QueryRow(ctx, `SELECT pg_relation_filenode(to_regclass(quote_ident($1) || '.' || quote_ident($2)))`,
		schema, ix.Table).Scan(&filenode); err != nil {
		return IndexFailed, fmt.Errorf("look up table %s.%s: %w", schema, ix.Table, err)
	}
	if filenode == nil {
		log.Debug("osm indexes: table missing, skipped")
		return IndexTableMissing, nil
	}

	indexes, err := tableIndexes(ctx, db, schema, ix.Table)
	if err != nil {
		return IndexFailed, fmt.Errorf("list indexes of %s.%s: %w", schema, ix.Table, err)
	}
	for _, ex := range indexes {
		if ex.satisfies(ix) {
			log.Debug("osm indexes: present", "as", ex.name)
			uniqueViolations.clear(key)
			return IndexPresent, nil
		}
	}
	for _, ex := range indexes {
		if !ex.valid && ex.name != ix.Name && ex.body == ix.Body {
			if noteKey := "invalid:" + schema + "." + ex.name; !loggedOnce.has(noteKey, *filenode) {
				loggedOnce.set(noteKey, *filenode)
				log.Warn("osm indexes: an invalid index with the same definition exists under another name; it is left alone and can be dropped",
					"invalid_index", ex.name)
			}
		}
	}

	if uniqueViolations.has(key, *filenode) {
		log.Debug("osm indexes: unique index not built again; the table still holds the duplicates of the last try")
		return IndexUniqueViolation, nil
	}

	// No valid equivalent. Look at what carries the entry's name.
	named, onTable, err := relationByName(ctx, db, schema, ix.Name, ix.Table)
	if err != nil {
		return IndexFailed, fmt.Errorf("look up name %s: %w", ix.Name, err)
	}
	if named != nil && (!onTable || named.valid) {
		// Another relation, or a valid index with another definition, has
		// the name. Leave it alone; an operator has to decide.
		log.Warn("osm indexes: name is taken by another relation or definition, not created",
			"on_table", onTable, "existing_body", named.body)
		return IndexNameConflict, nil
	}

	if beforeBuild != nil {
		if err := beforeBuild(ctx); err != nil {
			return IndexFailed, err
		}
	}

	action := IndexCreated
	if named != nil {
		// Invalid index under the entry's name, left by a failed concurrent
		// build: drop it and build again.
		if err := dropIndex(ctx, db, schema, ix.Name, concurrently); err != nil {
			if abortIndexRun(ctx, err) {
				return IndexFailed, fmt.Errorf("drop invalid index %s: %w", ix.Name, err)
			}
			log.Warn("osm indexes: dropping invalid index failed", "error", err)
			return IndexFailed, nil
		}
		action = IndexRebuilt
	}

	if indexBuildHook != nil {
		indexBuildHook(ix)
	}
	start := time.Now()
	log.Info("osm indexes: building index", "concurrently", concurrently, "rebuild", action == IndexRebuilt)
	_, err = db.Exec(ctx, ix.CreateSQL(schema, concurrently))
	if err == nil {
		uniqueViolations.clear(key)
		log.Info("osm indexes: index built", "action", string(action), "duration", time.Since(start).Round(time.Millisecond))
		return action, nil
	}

	// A failed concurrent build leaves an invalid index that costs writes
	// without serving reads; drop it unless the run has to stop, in which
	// case the next run rebuilds it.
	abort := abortIndexRun(ctx, err)
	if concurrently && !abort {
		if dropErr := dropIndex(ctx, db, schema, ix.Name, true); dropErr != nil {
			log.Warn("osm indexes: dropping index of failed build failed", "error", dropErr)
		}
	}
	if abort {
		return IndexFailed, fmt.Errorf("build index %s: %w", ix.Name, err)
	}
	var pgErr *pgconn.PgError
	errors.As(err, &pgErr)
	switch pgErr.Code {
	case "23505": // unique_violation
		uniqueViolations.set(key, *filenode)
		hint := "remove the duplicate rows, then restart the API or run 'api ensure-osm-indexes'"
		if ix.Table == "osm_ways" {
			hint = "deduplicate osm_ways by osm_id as osmWaysRestoreStmts does (keep the highest way_id), then restart the API or run 'api ensure-osm-indexes'"
		}
		log.Warn("osm indexes: unique index not built, the table holds duplicate values; not retried until the table is replaced or the API restarts",
			"error", err, "hint", hint)
		return IndexUniqueViolation, nil
	case "42703", "42704": // undefined_column, undefined_object (type, operator class)
		if noteKey := "column:" + key; !loggedOnce.has(noteKey, *filenode) {
			loggedOnce.set(noteKey, *filenode)
			log.Info("osm indexes: index not built, a column, type or operator class of its definition is missing", "error", err)
		}
		return IndexColumnMissing, nil
	}
	log.Warn("osm indexes: building index failed", "error", err, "duration", time.Since(start).Round(time.Millisecond))
	return IndexFailed, nil
}

// abortIndexRun tells whether err ends the whole run rather than one
// index: cancellation, lost connections and other non-SQL errors, and
// server states that pass (connection exceptions, resource shortage,
// operator intervention such as a shutdown, serialization failures and
// lock timeouts).
func abortIndexRun(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return true
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return true
	}
	switch pgErr.Code[:2] {
	case "08", "40", "53", "57":
		return true
	}
	return pgErr.Code == "55P03" // lock_not_available
}

// tableIndexes lists the indexes of schema.table.
func tableIndexes(ctx context.Context, db indexExecer, schema, table string) ([]existingIndex, error) {
	rows, err := db.Query(ctx, `
		SELECT c.relname::text, i.indisvalid, i.indisunique, `+indexBodySQL("i.indexrelid")+`
		FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		WHERE i.indrelid = to_regclass(quote_ident($1) || '.' || quote_ident($2))`, schema, table)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (existingIndex, error) {
		var ex existingIndex
		err := row.Scan(&ex.name, &ex.valid, &ex.unique, &ex.body)
		return ex, err
	})
}

// relationByName looks up the relation called name in schema. It returns
// nil when there is none; onTable tells whether it is an index on table.
func relationByName(ctx context.Context, db indexExecer, schema, name, table string) (*existingIndex, bool, error) {
	var (
		isIndexOnTable bool
		valid          *bool
		unique         *bool
		body           *string
	)
	err := db.QueryRow(ctx, `
		SELECT COALESCE(i.indrelid = to_regclass(quote_ident($1) || '.' || quote_ident($3)), false),
		       i.indisvalid, i.indisunique,
		       CASE WHEN i.indexrelid IS NOT NULL THEN `+indexBodySQL("i.indexrelid")+` END
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_index i ON i.indexrelid = c.oid
		WHERE n.nspname = $1 AND c.relname = $2`, schema, name, table).Scan(&isIndexOnTable, &valid, &unique, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	ex := &existingIndex{name: name, valid: true}
	if valid != nil {
		ex.valid = *valid
	}
	if unique != nil {
		ex.unique = *unique
	}
	if body != nil {
		ex.body = *body
	}
	return ex, isIndexOnTable, nil
}

func dropIndex(ctx context.Context, db indexExecer, schema, name string, concurrently bool) error {
	stmt := "DROP INDEX "
	if concurrently {
		stmt += "CONCURRENTLY "
	}
	_, err := db.Exec(ctx, stmt+"IF EXISTS "+schema+"."+name)
	return err
}

// unlockIndexMaintenance releases the maintenance lock with a fresh context,
// so it also runs after the caller's context ended. If the unlock fails the
// connection is closed instead: the session ends and the server drops the
// lock, so a pooled connection never keeps it.
func unlockIndexMaintenance(conn *pgxpool.Conn, key int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, key); err != nil {
		slog.Warn("osm indexes: advisory unlock failed; closing the connection", "error", err)
		closeConn(conn)
	}
}

func closeConn(conn *pgxpool.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = conn.Conn().Close(ctx)
}

// RequiredIndexMaintenanceRetry is how long the background maintenance
// waits before it tries again after a run that was skipped or had to stop.
const RequiredIndexMaintenanceRetry = 10 * time.Minute

// RequiredIndexMaintenanceInterval is how often the background maintenance
// checks the indexes after a finished run. A check on a complete database
// only reads the catalog.
const RequiredIndexMaintenanceInterval = 24 * time.Hour

// MaintenanceOptions configures RunRequiredIndexMaintenance.
type MaintenanceOptions struct {
	// StartDelay is the wait before the first run.
	StartDelay time.Duration
	// SchemaCurrent, if set, is checked before every run; a run is skipped
	// ("schema_outdated") while it returns an error, for example during a
	// rolling update whose new binary has not migrated yet.
	SchemaCurrent func(context.Context) error
}

// RunRequiredIndexMaintenance runs EnsureRequiredIndexes after
// opts.StartDelay and then every RequiredIndexMaintenanceInterval, retrying
// skipped or stopped runs after RequiredIndexMaintenanceRetry, until ctx
// ends. It is meant to run in its own goroutine.
func RunRequiredIndexMaintenance(ctx context.Context, pool *pgxpool.Pool, opts MaintenanceOptions) {
	wait := opts.StartDelay
	for {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		var res IndexEnsureResult
		var err error
		if opts.SchemaCurrent != nil {
			if schemaErr := opts.SchemaCurrent(ctx); schemaErr != nil {
				if ctx.Err() != nil {
					return
				}
				slog.Info("osm indexes: maintenance run skipped, schema not current", "error", schemaErr)
				res.Skipped = "schema_outdated"
			}
		}
		if res.Skipped == "" {
			res, err = EnsureRequiredIndexes(ctx, pool)
		}
		if ctx.Err() != nil {
			return
		}
		switch {
		case err != nil:
			slog.Warn("osm indexes: maintenance run stopped", "error", err, "retry_in", RequiredIndexMaintenanceRetry)
		case res.Skipped != "":
			slog.Info("osm indexes: maintenance run skipped", "reason", res.Skipped, "retry_in", RequiredIndexMaintenanceRetry)
		default:
			logIndexEnsureResult("osm indexes: maintenance run finished", res)
		}
		wait = nextMaintenanceWait(res, err)
	}
}

// nextMaintenanceWait decides when the next background run starts: soon
// after a run that was skipped or had to stop, otherwise after the regular
// interval. Index problems of a finished run (duplicates, missing columns)
// do not shorten the wait; they need an operator or a new table version.
func nextMaintenanceWait(res IndexEnsureResult, err error) time.Duration {
	if err != nil || res.Skipped != "" {
		return RequiredIndexMaintenanceRetry
	}
	return RequiredIndexMaintenanceInterval
}

func logIndexEnsureResult(msg string, res IndexEnsureResult) {
	slog.Info(msg,
		"present", res.Actions[IndexPresent],
		"created", res.Actions[IndexCreated],
		"rebuilt", res.Actions[IndexRebuilt],
		"table_missing", res.Actions[IndexTableMissing],
		"column_missing", res.Actions[IndexColumnMissing],
		"name_conflict", res.Actions[IndexNameConflict],
		"unique_violation", res.Actions[IndexUniqueViolation],
		"failed", res.Actions[IndexFailed])
}

// requiredIndexTables returns the tables of requiredIndexes in list order,
// each once.
func requiredIndexTables() []string {
	var tables []string
	seen := make(map[string]bool)
	for _, ix := range requiredIndexes {
		if !seen[ix.Table] {
			seen[ix.Table] = true
			tables = append(tables, ix.Table)
		}
	}
	return tables
}
