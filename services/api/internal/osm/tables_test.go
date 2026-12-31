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
	script := string(LuaScript)
	defs := luaTable.FindAllStringSubmatch(script, -1)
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
		             AND NOT attisdropped AND attname IN ('source_region', 'region_id')),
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

// An update keeps a row only if the file supplies the type of the column.
// A different type rewrites every row of the table each time.
func TestImportTypesMatchMigratedSchema(t *testing.T) {
	pool := testdb.Open(t)
	script := string(LuaScript)
	column := regexp.MustCompile(`column\s*=\s*'(\w+)',\s*type\s*=\s*'(\w+)'`)
	defs := luaTable.FindAllStringSubmatchIndex(script, -1)
	checked := 0
	for i, def := range defs {
		end := len(script)
		if i+1 < len(defs) {
			end = defs[i+1][0]
		}
		table := script[def[4]:def[5]]
		for _, m := range column.FindAllStringSubmatch(script[def[1]:end], -1) {
			typ := m[2]
			if strings.HasSuffix(typ, "linestring") {
				typ = "geometry"
			}
			var ok bool
			var got string
			if err := pool.QueryRow(t.Context(), `SELECT atttypid=$3::text::regtype, format_type(atttypid,atttypmod)
				FROM pg_attribute WHERE attrelid=$1::text::regclass AND attname=$2 AND NOT attisdropped`,
				table, m[1], typ).Scan(&ok, &got); err != nil {
				t.Fatalf("%s.%s: %v", table, m[1], err)
			}
			if !ok {
				t.Errorf("%s.%s: file has %s, table has %s", table, m[1], m[2], got)
			}
			checked++
		}
	}
	if want := strings.Count(script, "{ column = '"); checked != want {
		t.Errorf("checked %d columns, want %d", checked, want)
	}
}
