package osm

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
)

func TestImportTablesMatchLua(t *testing.T) {
	// Shorthand definitions take the name first. define_table takes an
	// options table with a name field, possibly after the index options.
	definition := regexp.MustCompile(`osm2pgsql\.define_(\w*?)table\(\s*(?:\{[^'"]*?\bname\s*=\s*)?['"](\w+)['"]`)
	script := string(LuaScript)
	defs := definition.FindAllStringSubmatch(script, -1)
	if len(defs) != strings.Count(script, "osm2pgsql.define_") {
		t.Fatal("unrecognized table definition in skadia-osm.lua")
	}
	var names, areas []string
	for _, m := range defs {
		names = append(names, m[2])
		if m[1] == "area_" {
			areas = append(areas, m[2])
		}
	}
	osmtest.CheckImportTables(t, names, "osm_way_regions", "osm_route_regions")
	for _, table := range osmtables.All() {
		if table.ValidateArea != slices.Contains(areas, table.Name) {
			t.Errorf("%s: ValidateArea = %v disagrees with Lua area definition", table.Name, table.ValidateArea)
		}
	}
}

func TestImportTablesMatchMigratedSchema(t *testing.T) {
	pool := testdb.Open(t)
	db := pool.Config().ConnConfig.Database
	rows, err := pool.Query(t.Context(), `
		SELECT c.relname,
		       ARRAY(SELECT attname::text FROM pg_attribute WHERE attrelid = c.oid
		             AND NOT attisdropped AND attname IN ('source_region', 'region_id', 'route_osm_id')),
		       has_table_privilege($1::name, c.oid, 'SELECT'),
		       has_table_privilege($2::name, c.oid, 'SELECT')
		FROM pg_class c
		WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p')
		  AND starts_with(c.relname, 'osm_')
		  AND c.relname NOT IN ('osm_import_regions', 'osm_country_boundary_sources',
		                        'osm_country_boundary_edges', 'osm_country_boundary_cells')`,
		dbrole.ForDatabase(dbrole.Tiles, db), dbrole.ForDatabase(dbrole.SQLAgent, db))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns := map[osmtables.Region][]string{
		osmtables.SourceRegion: {"source_region"},
		osmtables.Junction:     {"region_id"},
		osmtables.ViaRoute:     {"route_osm_id"},
		osmtables.ViaJunction:  {},
	}
	byName := make(map[string]osmtables.Table)
	for _, table := range osmtables.All() {
		byName[table.Name] = table
	}
	var names []string
	for rows.Next() {
		var name string
		var regionColumns []string
		var tiles, agent bool
		if err := rows.Scan(&name, &regionColumns, &tiles, &agent); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
		table := byName[name]
		if want, ok := columns[table.Region]; !ok || !slices.Equal(regionColumns, want) {
			t.Errorf("%s: migrated region columns %v, want %v", name, regionColumns, want)
		}
		if tiles != table.TileServer || agent != table.SQLAgent {
			t.Errorf("%s: migrated SELECT grants (tiles=%v, agent=%v) disagree with %+v", name, tiles, agent, table)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	osmtest.CheckImportTables(t, names)
}
