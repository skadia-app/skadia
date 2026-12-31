package osm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// updateFixture updates regions from one complete staging schema. Each
// update is checked against a full replacement from the same state.
type updateFixture struct{ *firstFixture }

func newUpdateFixture(t *testing.T) updateFixture {
	t.Helper()
	f := updateFixture{newFirstFixture(t)}
	f.stage(t)
	f.exec(t, "CREATE SCHEMA saved")
	f.reset(t)
	return f
}

// fileTables are the tables a file supplies.
func fileTables() []osmtables.Table {
	return slices.DeleteFunc(osmtables.All(), func(t osmtables.Table) bool { return t.Region == osmtables.Junction })
}

func (f updateFixture) emptyFile(t *testing.T) {
	t.Helper()
	for _, table := range fileTables() {
		f.exec(t, "TRUNCATE staging_sample."+table.Name)
	}
}

func (f updateFixture) reset(t *testing.T) {
	t.Helper()
	f.emptyFile(t)
	f.exec(t, "TRUNCATE "+strings.Join(importNames("public"), ","))
}

// fill adds artificial objects to a table of the file. Every column gets a
// value, so a new column or type cannot go unnoticed.
func (f updateFixture) fill(t *testing.T, table osmtables.Table, from, to int) {
	t.Helper()
	columns, err := readImportColumns(t.Context(), f.Pool, "staging_sample."+table.Name)
	if err != nil {
		t.Fatal(err)
	}
	var names, values []string
	for _, c := range columns {
		value := map[string]string{
			"bigint": "i", "integer": "i", "smallint": "i", "text": "'" + c.name + " ' || i", "real": "i + 0.1",
			"boolean": "i % 2 = 0", "jsonb": "jsonb_build_object('key', i)",
			"geometry(LineString,4326)":      "ST_MakeLine(ST_Point(i, 1, 4326), ST_Point(i, 2, 4326))",
			"geometry(MultiLineString,4326)": "ST_Multi(ST_MakeLine(ST_Point(i, 1, 4326), ST_Point(i, 2, 4326)))",
			"geometry(Geometry,4326)":        "ST_MakeEnvelope(i, 1, i + 1, 2, 4326)",
		}[c.typ]
		if c.name == "osm_type" {
			value = "'N'"
		}
		if value == "" {
			t.Fatalf("no artificial value for %s.%s %s", table.Name, c.name, c.typ)
		}
		names, values = append(names, c.name), append(values, value)
	}
	f.exec(t, fmt.Sprintf("INSERT INTO staging_sample.%s (%s) SELECT %s FROM generate_series(%d,%d) i",
		table.Name, strings.Join(names, ","), strings.Join(values, ","), from, to))
}

func (f updateFixture) texts(t *testing.T, sql string, args ...any) []string {
	t.Helper()
	rows, err := f.Pool.Query(t.Context(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// content is every row of the 17 tables without the serial number, as exact
// text and with its number of copies.
func (f updateFixture) content(t *testing.T) map[string][]string {
	t.Helper()
	got := make(map[string][]string)
	for _, table := range importNames("") {
		cols := f.texts(t, `SELECT quote_ident(a.attname) FROM pg_attribute a
			LEFT JOIN pg_attrdef d ON d.adrelid=a.attrelid AND d.adnum=a.attnum
			WHERE a.attrelid=$1::text::regclass AND a.attnum>0 AND NOT a.attisdropped
			  AND coalesce(pg_get_expr(d.adbin,d.adrelid),'') NOT LIKE 'nextval(%'`, table)
		got[table] = f.texts(t, "SELECT r FROM (SELECT ROW("+strings.Join(cols, ",")+")::text AS r FROM "+table+`) x ORDER BY r COLLATE "C"`)
	}
	return got
}

// places identifies the stored version of each row of the region, and of
// every way.
func (f updateFixture) places(t *testing.T, region string) map[string][]string {
	t.Helper()
	got := make(map[string][]string)
	for _, table := range osmtables.All() {
		switch table.Region {
		case osmtables.ViaJunction:
			got[table.Name] = f.texts(t, "SELECT osm_id || ' ' || ctid || '/' || xmin FROM "+table.Name+" ORDER BY osm_id")
		case osmtables.SourceRegion:
			got[table.Name] = f.texts(t, "SELECT ctid || '/' || xmin FROM "+table.Name+" WHERE source_region=$1", region)
		case osmtables.Junction:
			got[table.Name] = f.texts(t, "SELECT ctid || '/' || xmin FROM "+table.Name+" WHERE region_id=$1", region)
		}
	}
	return got
}

func (f updateFixture) copyTables(t *testing.T, save bool) {
	t.Helper()
	for _, table := range importNames("") {
		if save {
			f.exec(t, "DROP TABLE IF EXISTS saved."+table+"; CREATE TABLE saved."+table+" AS TABLE public."+table)
		} else {
			f.exec(t, "TRUNCATE public."+table+"; INSERT INTO public."+table+" OVERRIDING SYSTEM VALUE TABLE saved."+table)
		}
	}
}

// replaceAll is the update that rewrites every row of the region.
func (f updateFixture) replaceAll(t *testing.T, region string) error {
	t.Helper()
	return importTransaction(t.Context(), f.publisher, func(tx pgx.Tx) error {
		return mergeRegionRows(t.Context(), tx, &regionUpdate{region: region, staging: "staging_sample"}, "", nil)
	})
}

func compareContent(t *testing.T, got, want map[string][]string) {
	t.Helper()
	for _, table := range importNames("") {
		if !slices.Equal(got[table], want[table]) {
			t.Errorf("%s differs from a full replacement\ngot  %q\nwant %q", table, got[table], want[table])
		}
	}
}

// update replaces every row of the region, restores the state before, and
// updates it with the comparison. Both must end with the same rows.
func (f updateFixture) update(t *testing.T, region string) map[string]rowChanges {
	t.Helper()
	ctx := t.Context()
	f.copyTables(t, true)
	if err := f.replaceAll(t, region); err != nil {
		t.Fatal(err)
	}
	f.finalizeRegionImport(ctx, region, nopProgress{})
	want := f.content(t)
	f.copyTables(t, false)

	before := f.places(t, region)
	u, err := updateRegion(ctx, f.publisher, region, "staging_sample", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !u.compare {
		t.Fatal("update repeated without comparison")
	}
	after := f.places(t, region)
	f.finalizeRegionImport(ctx, region, nopProgress{})
	compareContent(t, f.content(t), want)

	changes := make(map[string]rowChanges)
	written := false
	for table, c := range u.changes {
		changes[table] = *c
		written = written || c.deleted+c.inserted+c.overwritten > 0
	}
	// The refresh of route flags is not counted, so ways are checked only if
	// nothing else was written.
	if !written && !slices.Equal(after["osm_ways"], before["osm_ways"]) {
		t.Errorf("ways written without a change\nbefore %q\nafter  %q", before["osm_ways"], after["osm_ways"])
	}
	for table, c := range changes {
		if table == "osm_ways" {
			continue
		}
		kept := 0
		for _, place := range after[table] {
			if slices.Contains(before[table], place) {
				kept++
			}
		}
		if int64(kept) != c.unchanged || int64(len(after[table])-kept) != c.inserted || int64(len(before[table])-kept) != c.deleted {
			t.Errorf("%s: counted %+v, but kept %d of %d rows and now has %d", table, c, kept, len(before[table]), len(after[table]))
		}
	}
	return changes
}

func checkChanges(t *testing.T, got map[string]rowChanges, table string, want rowChanges) {
	t.Helper()
	if got[table] != want {
		t.Errorf("%s: %+v, want %+v", table, got[table], want)
	}
}

// Every table of the list takes the content of the file and writes only what
// differs.
func TestUpdateEveryTable(t *testing.T) {
	f := newUpdateFixture(t)
	for _, table := range fileTables() {
		f.fill(t, table, 1, 3)
	}
	for name, got := range f.update(t, "sample") {
		if want := (rowChanges{inserted: 3}); got != want {
			t.Errorf("first update of %s: %+v, want %+v", name, got, want)
		}
	}
	check := func(what string, rows, links rowChanges) {
		t.Helper()
		changes := f.update(t, "sample")
		if len(changes) != len(osmtables.All()) {
			t.Fatalf("%s: counted %d tables", what, len(changes))
		}
		for _, table := range osmtables.All() {
			want := rows
			if table.Region == osmtables.Junction {
				want = links
			}
			if changes[table.Name] != want {
				t.Errorf("%s: %s %+v, want %+v", what, table.Name, changes[table.Name], want)
			}
		}
	}
	check("same file", rowChanges{unchanged: 3}, rowChanges{unchanged: 3})
	if err := f.replaceAll(t, "sample"); err != nil {
		t.Fatal(err)
	}
	check("after a full replacement", rowChanges{unchanged: 3}, rowChanges{unchanged: 3})
	for _, table := range fileTables() {
		if table.Name == "osm_route_members" {
			f.exec(t, "UPDATE staging_sample.osm_route_members SET role='' WHERE route_osm_id=2")
		} else {
			f.exec(t, "UPDATE staging_sample."+table.Name+" SET name='changed' WHERE osm_id=2")
		}
	}
	check("one changed", rowChanges{unchanged: 2, deleted: 1, inserted: 1}, rowChanges{unchanged: 3})
	for _, table := range fileTables() {
		id := "osm_id"
		if table.RouteID != "" {
			id = table.RouteID
		}
		f.exec(t, "DELETE FROM staging_sample."+table.Name+" WHERE "+id+"=1")
		f.fill(t, table, 4, 4)
	}
	check("one gone, one new", rowChanges{unchanged: 2, deleted: 1, inserted: 1}, rowChanges{unchanged: 2, deleted: 1, inserted: 1})

	// No category left: every row of the region goes.
	f.emptyFile(t)
	for name, got := range f.update(t, "sample") {
		if want := (rowChanges{deleted: 3}); got != want {
			t.Errorf("empty file: %s %+v, want %+v", name, got, want)
		}
	}
}

// The comparison is exact. In each case a looser one, given as SQL over the
// old row o and the new row n, takes the two for equal.
func TestUpdateRowValues(t *testing.T) {
	f := newUpdateFixture(t)
	for _, tc := range []struct {
		name, table, set, looser string
	}{
		{"value", "osm_pois", "name='other'", ""},
		{"value to null", "osm_pois", "name=NULL", ""},
		{"null to value", "osm_lifts", "aerialway='gondola'", ""},
		{"null to empty text", "osm_lifts", "aerialway=''", "coalesce(o.aerialway,'')=coalesce(n.aerialway,'')"},
		{"smallest step of a number", "osm_pois", "ele=1.1000001", "round(o.ele::numeric,6)=round(n.ele::numeric,6)"},
		{"negative zero", "osm_routes", "distance='-0'", "o.distance=n.distance"},
		{"digits in a tag", "osm_routes", `tags='{"key":1.0}'`, "o.tags=n.tags"},
		{"geometry", "osm_forests", "geom=ST_Translate(geom,0.0000001,0)", "ST_SnapToGrid(o.geom,0.000001)=ST_SnapToGrid(n.geom,0.000001)"},
		{"order of points", "osm_forests", "geom=ST_Reverse(geom)", "ST_Equals(o.geom,n.geom)"},
		{"kind of geometry", "osm_forests", "geom=ST_Multi(geom)", "ST_Equals(o.geom,n.geom)"},
		{"way value", "osm_ways", "name='other'", ""},
		{"way value to null", "osm_ways", "lanes=NULL", ""},
		{"way null to empty text", "osm_ways", "ref=''", "coalesce(o.ref,'')=coalesce(n.ref,'')"},
		{"digits in a tag of a way", "osm_ways", `tags='{"key":1.0}'`, "o.tags=n.tags"},
		{"smallest step of a point", "osm_ways", "geom=ST_SetPoint(geom,1,ST_Point(1,2.0000000000000004,4326))", "ST_SnapToGrid(o.geom,0.000001)=ST_SnapToGrid(n.geom,0.000001)"},
		{"order of points of a way", "osm_ways", "geom=ST_Reverse(geom)", "ST_Equals(o.geom,n.geom)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.reset(t)
			i := slices.IndexFunc(osmtables.All(), func(x osmtables.Table) bool { return x.Name == tc.table })
			f.fill(t, osmtables.All()[i], 1, 3)
			file := "staging_sample." + tc.table
			switch tc.table {
			case "osm_lifts":
				f.exec(t, "UPDATE "+file+" SET aerialway=NULL")
			case "osm_routes":
				f.exec(t, "UPDATE "+file+" SET distance=0")
			case "osm_ways":
				f.exec(t, "UPDATE "+file+" SET ref=NULL")
			}
			f.update(t, "sample")
			f.exec(t, "UPDATE "+file+" SET "+tc.set+" WHERE osm_id=1")
			if tc.looser != "" {
				f.check(t, "(SELECT "+tc.looser+" FROM "+tc.table+" o JOIN "+file+" n USING (osm_id) WHERE osm_id=1)")
			}
			checkChanges(t, f.update(t, "sample"), tc.table, rowChanges{unchanged: 2, deleted: 1, inserted: 1})
			checkChanges(t, f.update(t, "sample"), tc.table, rowChanges{unchanged: 3})
		})
	}
}

// An object can have several rows, and equal rows can occur several times.
func TestUpdateRepeatedRows(t *testing.T) {
	f := newUpdateFixture(t)
	add := func(values string) {
		f.exec(t, `INSERT INTO staging_sample.osm_pois(osm_id,osm_type,category,type,name,geom)
			SELECT id,kind,'sport','sport',name,ST_Point(1,1,4326) FROM (VALUES `+values+`) v(id,kind,name)`)
	}
	remove := func(where string) {
		f.exec(t, "DELETE FROM staging_sample.osm_pois WHERE ctid=(SELECT min(ctid) FROM staging_sample.osm_pois WHERE "+where+")")
	}
	for _, tc := range []struct {
		name   string
		change func()
		want   rowChanges
	}{
		{"none", func() {}, rowChanges{unchanged: 6}},
		{"one of several rows changes", func() { remove("name='climbing'"); add("(1,'N','bouldering')") }, rowChanges{unchanged: 5, deleted: 1, inserted: 1}},
		{"one more row", func() { add("(1,'N','diving')") }, rowChanges{unchanged: 6, inserted: 1}},
		{"one row less", func() { remove("name='swimming'") }, rowChanges{unchanged: 5, deleted: 1}},
		{"node with the number of a way changes", func() { remove("osm_id=2 AND osm_type='N'"); add("(2,'N','other')") }, rowChanges{unchanged: 5, deleted: 1, inserted: 1}},
		{"copy gone", func() { remove("name='twin'") }, rowChanges{unchanged: 4, deleted: 2, inserted: 1}},
		{"third copy", func() { add("(3,'N','twin')") }, rowChanges{unchanged: 4, deleted: 2, inserted: 3}},
		{"copy changed", func() { remove("name='twin'"); add("(3,'N','single')") }, rowChanges{unchanged: 4, deleted: 2, inserted: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.reset(t)
			add("(1,'N','climbing'),(1,'N','swimming'),(2,'N','pool'),(2,'W','pool'),(3,'N','twin'),(3,'N','twin')")
			f.update(t, "sample")
			tc.change()
			checkChanges(t, f.update(t, "sample"), "osm_pois", tc.want)
		})
	}
}

// A repaired area differs from the file. An area whose repair the table
// rejects leaves every area of the region as in the file.
func TestUpdateRepairedAreas(t *testing.T) {
	f := newUpdateFixture(t)
	f.exec(t, `INSERT INTO staging_sample.osm_forests(osm_id,geom) VALUES
		(1,ST_GeomFromText('POLYGON((0 0,1 1,0 1,1 0,0 0))',4326)), (2,ST_MakeEnvelope(1,1,2,2,4326))`)
	f.exec(t, "ALTER TABLE osm_forests ADD CHECK (ST_Dimension(geom)=2)")
	valid := "(SELECT bool_and(ST_IsValid(geom)) FROM osm_forests)"
	rewritten := rowChanges{unchanged: 1, deleted: 1, inserted: 1}
	f.update(t, "sample")
	for range 2 {
		f.check(t, valid)
		checkChanges(t, f.update(t, "sample"), "osm_forests", rewritten)
	}
	f.exec(t, `INSERT INTO staging_sample.osm_forests(osm_id,geom) VALUES
		(3,ST_GeomFromText('POLYGON((1 1,2 2,1 1,1 1))',4326))`)
	checkChanges(t, f.update(t, "sample"), "osm_forests", rowChanges{unchanged: 1, deleted: 1, inserted: 2})
	f.check(t, "(SELECT count(*)=2 FROM osm_forests WHERE NOT ST_IsValid(geom))")
	checkChanges(t, f.update(t, "sample"), "osm_forests", rowChanges{unchanged: 3})
	f.exec(t, "DELETE FROM staging_sample.osm_forests WHERE osm_id=3")
	checkChanges(t, f.update(t, "sample"), "osm_forests", rowChanges{unchanged: 2, deleted: 1})
	f.check(t, valid)
}

func TestUpdateColumnTypes(t *testing.T) {
	f := newUpdateFixture(t)
	for _, name := range []string{"osm_ways", "osm_boundaries", "osm_forests", "osm_lifts", "osm_pistes"} {
		i := slices.IndexFunc(osmtables.All(), func(x osmtables.Table) bool { return x.Name == name })
		f.fill(t, osmtables.All()[i], 1, 3)
	}
	f.exec(t, "UPDATE staging_sample.osm_forests SET geom=ST_Multi(geom)")
	f.update(t, "sample")

	// The numbers are equal, only their types differ.
	f.exec(t, "ALTER TABLE staging_sample.osm_boundaries ALTER admin_level TYPE smallint")
	f.check(t, "(SELECT bool_and(o.admin_level=n.admin_level) FROM osm_boundaries o JOIN staging_sample.osm_boundaries n USING (osm_id))")
	f.exec(t, "ALTER TABLE staging_sample.osm_ways ALTER lanes TYPE integer")
	// A narrower form of the same type accepts the same values.
	f.exec(t, "ALTER TABLE osm_forests ALTER geom TYPE geometry(MultiPolygon,4326)")
	f.exec(t, "ALTER TABLE staging_sample.osm_forests ADD only_in_file text DEFAULT 'x'")
	for range 2 {
		changes := f.update(t, "sample")
		checkChanges(t, changes, "osm_boundaries", rowChanges{deleted: 3, inserted: 3})
		checkChanges(t, changes, "osm_ways", rowChanges{deleted: 3, inserted: 3})
		checkChanges(t, changes, "osm_forests", rowChanges{unchanged: 3})
	}

	fails := func(code string) {
		t.Helper()
		before := f.content(t)
		_, got := updateRegion(t.Context(), f.publisher, "sample", "staging_sample", "", nil)
		for _, err := range []error{got, f.replaceAll(t, "sample")} {
			if pg, ok := errors.AsType[*pgconn.PgError](err); !ok || pg.Code != code {
				t.Errorf("got %v, want %s", err, code)
			}
		}
		if !maps.EqualFunc(f.content(t), before, slices.Equal) {
			t.Error("failed update changed rows")
		}
	}
	for _, table := range []string{"osm_pistes", "osm_ways"} {
		f.exec(t, "ALTER TABLE "+table+" ALTER lit DROP DEFAULT, ALTER lit TYPE integer USING lit::integer")
		fails("42804")
		f.exec(t, "TRUNCATE staging_sample."+table)
		fails("42804")
		f.exec(t, "ALTER TABLE "+table+" ALTER lit TYPE boolean USING lit<>0")
	}
	f.exec(t, "ALTER TABLE osm_boundaries ALTER protect_class TYPE varchar(20); UPDATE staging_sample.osm_boundaries SET protect_class=repeat('x',21)")
	fails("22001")
	f.exec(t, "TRUNCATE staging_sample.osm_boundaries")

	// A column the file does not supply keeps its values.
	f.exec(t, "ALTER TABLE osm_lifts ADD own text NOT NULL DEFAULT 'kept'; ALTER TABLE osm_lifts ALTER own DROP DEFAULT")
	u, err := updateRegion(t.Context(), f.publisher, "sample", "staging_sample", "", nil)
	if err != nil || u.count("osm_lifts").unchanged != 3 {
		t.Fatal(u.count("osm_lifts"), err)
	}
	f.check(t, "(SELECT count(*)=3 AND bool_and(own='kept') FROM osm_lifts)")
	f.exec(t, "UPDATE staging_sample.osm_lifts SET name='changed' WHERE osm_id=1")
	fails("23502")
}

// Rows of a neighbour, of no region and of an unknown source, and the
// changes of later steps, end as after a full replacement.
func TestUpdateSharedState(t *testing.T) {
	f := newUpdateFixture(t)
	for _, table := range fileTables() {
		f.fill(t, table, 1, 3)
	}
	f.exec(t, "UPDATE staging_sample.osm_routes SET route='hiking', network='lwn'")
	f.update(t, "a")
	f.exec(t, "UPDATE staging_sample.osm_ways SET name='of b'")
	f.update(t, "b")
	f.exec(t, `INSERT INTO osm_pois(osm_id,osm_type,category,type,geom) VALUES (1,'N','sport','sport',ST_Point(1,1,4326))`)
	f.exec(t, "UPDATE staging_sample.osm_pois SET name='of a' WHERE osm_id=1")
	changes := f.update(t, "a")
	checkChanges(t, changes, "osm_pois", rowChanges{unchanged: 2, deleted: 1, inserted: 1})
	checkChanges(t, changes, "osm_ways", rowChanges{unchanged: 3})
	checkChanges(t, changes, "osm_route_regions", rowChanges{unchanged: 3})
	f.check(t, "(SELECT count(*)=3 FROM osm_pois WHERE source_region='b' AND name<>'of a') AND (SELECT count(*)=1 FROM osm_pois WHERE source_region IS NULL)")

	for _, state := range []string{
		// Flags of a way without a member, and a member that is gone.
		"UPDATE osm_ways SET is_cycleroute=true, cycleroute_network='icn' WHERE osm_id=1; DELETE FROM staging_sample.osm_route_members WHERE way_osm_id=2",
		// A route of unknown origin and one of a region that no longer owns it.
		`INSERT INTO osm_routes(osm_id,route,network,geom,source_region)
			SELECT osm_id,'bicycle','icn',geom,s FROM staging_sample.osm_routes, unnest(ARRAY['','gone']) s WHERE osm_id<3;
		 INSERT INTO osm_route_members(route_osm_id,way_osm_id,source_region) VALUES (1,1,''),(1,2,'gone')`,
		// A row was lost, and one was added after the last update.
		`DELETE FROM osm_routes WHERE osm_id=3 AND source_region='a'; INSERT INTO osm_route_regions VALUES (9,'a')`,
		// A rectangle removes places outside and adds country outlines.
		`DELETE FROM osm_pois WHERE osm_id=3; INSERT INTO osm_boundaries(osm_id,admin_level,geom,source_region)
			VALUES (-5,2,ST_MakeEnvelope(0,0,1,1,4326),'a')`,
	} {
		f.exec(t, state)
		f.update(t, "a")
	}
	changes = f.update(t, "a")
	for _, table := range osmtables.All() {
		if table.Region == osmtables.SourceRegion {
			checkChanges(t, changes, table.Name, rowChanges{unchanged: int64(len(f.places(t, "a")[table.Name]))})
		}
	}
}

// The index of a country outline belongs to one stored version of its row.
func TestUpdateKeepsBoundaryIndex(t *testing.T) {
	f := newUpdateFixture(t)
	f.exec(t, `INSERT INTO staging_sample.osm_boundaries(osm_id,name,boundary_type,admin_level,country_code,geom)
		VALUES (1,'Sample','administrative',2,'ZZ',ST_MakeEnvelope(1,1,2,2,4326))`)
	run := func(update func() error) string {
		t.Helper()
		if err := update(); err != nil {
			t.Fatal(err)
		}
		f.finalizeRegionImport(t.Context(), "sample", nopProgress{})
		return strings.Join(f.texts(t, "SELECT ctid || s::text FROM osm_country_boundary_sources s"), "")
	}
	update := func() error {
		_, err := updateRegion(t.Context(), f.publisher, "sample", "staging_sample", "", nil)
		return err
	}
	first := run(update)
	if again := run(update); first == "" || again != first {
		t.Errorf("index entry %q became %q", first, again)
	}
	if replaced := run(func() error { return f.replaceAll(t, "sample") }); replaced == first {
		t.Error("a new row version kept the old index entry")
	}
}

// Every kind of way in the file and in the table. The numbers of the ways say
// which is which.
func TestUpdateWays(t *testing.T) {
	f := newUpdateFixture(t)
	ways := osmtables.All()[0]
	f.fill(t, ways, 1, 14)
	f.update(t, "a")
	f.exec(t, `
		-- 1 is new. 3, 7 and 11 belong only to b, 6, 10 and 14 to both, 4, 8 and 12 to none.
		DELETE FROM osm_ways WHERE osm_id=1;
		DELETE FROM osm_way_regions WHERE osm_id IN (1,3,4,7,8,11,12);
		INSERT INTO osm_way_regions SELECT unnest(ARRAY[3,6,7,10,11,14]), 'b';
		UPDATE staging_sample.osm_ways SET name='new' WHERE osm_id IN (5,6,7,8);
		DELETE FROM staging_sample.osm_ways WHERE osm_id IN (9,10,11,12);
		UPDATE osm_ways SET length_m=NULL WHERE osm_id IN (13,14);
		-- No file supplies this column.
		UPDATE osm_ways SET forest_pct=7 WHERE osm_id BETWEEN 5 AND 12`)
	const places = "SELECT osm_id || ' ' || ctid || '/' || xmin FROM osm_ways WHERE osm_id IN (2,3,4,10,11,12) ORDER BY osm_id"
	changes := f.update(t, "a")
	checkChanges(t, changes, "osm_ways", rowChanges{unchanged: 3, deleted: 3, inserted: 3, overwritten: 4})
	checkChanges(t, changes, "osm_way_regions", rowChanges{unchanged: 5, deleted: 2, inserted: 5})

	// Once more from the same state, for the place of each row.
	f.copyTables(t, false)
	before := f.texts(t, places)
	if _, err := updateRegion(t.Context(), f.publisher, "a", "staging_sample", "", nil); err != nil {
		t.Fatal(err)
	}
	if after := f.texts(t, places); len(after) != 6 || !slices.Equal(after, before) {
		t.Errorf("ways written without a change\nbefore %q\nafter  %q", before, after)
	}
	f.check(t, `(SELECT array_agg(osm_id ORDER BY osm_id)=ARRAY[1,2,3,4,5,6,7,8,10,11,12,13,14]::bigint[]
		AND bool_and(length_m IS NOT NULL) AND bool_and((name='new')=(osm_id BETWEEN 5 AND 8))
		AND bool_and((forest_pct IS NOT NULL)=(osm_id IN (6,7,8,10,11,12))) FROM osm_ways)`)
	f.check(t, `(SELECT array_agg(osm_id ORDER BY osm_id)=ARRAY[1,2,3,4,5,6,7,8,13,14]::bigint[] FROM osm_way_regions WHERE region_id='a')
		AND (SELECT array_agg(osm_id ORDER BY osm_id)=ARRAY[3,6,7,10,11,14]::bigint[] FROM osm_way_regions WHERE region_id='b')`)
	// Unlike a full replacement, an unchanged way keeps such a column.
	f.exec(t, "UPDATE osm_ways SET forest_pct=NULL")
	changes = f.update(t, "a")
	checkChanges(t, changes, "osm_ways", rowChanges{unchanged: 10})
	checkChanges(t, changes, "osm_way_regions", rowChanges{unchanged: 10})
}

// A way with several rows in the file is compared by the row that is written.
func TestUpdateRepeatedWays(t *testing.T) {
	f := newUpdateFixture(t)
	add := func(values string) {
		f.exec(t, `INSERT INTO staging_sample.osm_ways(osm_id,name,highway,geom)
			SELECT id,name,highway,ST_GeomFromText('LINESTRING(1 1,1 2)',4326) FROM (VALUES `+values+`) v(id,name,highway)`)
	}
	remove := func(name string) { f.exec(t, "DELETE FROM staging_sample.osm_ways WHERE name='"+name+"'") }
	same, one := rowChanges{unchanged: 2}, rowChanges{unchanged: 1, deleted: 1, inserted: 1}
	for _, tc := range []struct {
		name   string
		change func()
		want   rowChanges
		names  string
	}{
		{"none", func() {}, same, "last,boat"},
		{"rows not taken change", func() {
			remove("first")
			remove("last")
			remove("road")
			add("(1,'other','path'),(1,'last','track'),(2,'other','track')")
		}, same, "last,boat"},
		{"copy of the row taken", func() { add("(1,'last','track'),(2,'boat','ferry')") }, same, "last,boat"},
		{"another row read last", func() { add("(1,'later','track')") }, one, "later,boat"},
		{"row read last gone", func() { remove("last") }, one, "first,boat"},
		{"ferry gone", func() { remove("boat") }, one, "last,road"},
		{"ferry instead of the row read last", func() { add("(1,'ship','ferry'),(1,'later','track')") }, one, "ship,boat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.reset(t)
			add("(1,'first','path'),(1,'last','track'),(2,'boat','ferry'),(2,'road','track')")
			f.update(t, "sample")
			tc.change()
			checkChanges(t, f.update(t, "sample"), "osm_ways", tc.want)
			f.check(t, "(SELECT string_agg(name,',' ORDER BY osm_id)='"+tc.names+"' FROM osm_ways)")
		})
	}
}

// Two regions share ways. The last import decides the content, and a way
// stays until no region has it.
func TestUpdateSharedWays(t *testing.T) {
	f := newUpdateFixture(t)
	ways := osmtables.All()[0]
	f.fill(t, ways, 1, 2)
	step := func(region string, way, links rowChanges) {
		t.Helper()
		changes := f.update(t, region)
		checkChanges(t, changes, "osm_ways", way)
		checkChanges(t, changes, "osm_way_regions", links)
	}
	kept, added := rowChanges{unchanged: 2}, rowChanges{inserted: 2}
	step("a", added, added)
	step("b", kept, added)
	step("a", kept, kept)
	for _, region := range []string{"a", "b", "a", "b"} {
		f.exec(t, "UPDATE staging_sample.osm_ways SET name='of "+region+"'")
		step(region, rowChanges{overwritten: 2}, kept)
		step(region, kept, kept)
	}
	if err := f.ClearRegionData(t.Context(), "b", ""); err != nil {
		t.Fatal(err)
	}
	f.check(t, "(SELECT count(*)=2 AND bool_and(name='of b') FROM osm_ways)")
	f.exec(t, "UPDATE staging_sample.osm_ways SET name='of a'")
	step("a", rowChanges{deleted: 2, inserted: 2}, kept)

	step("b", kept, added)
	f.exec(t, "DELETE FROM staging_sample.osm_ways WHERE osm_id=1")
	step("a", rowChanges{unchanged: 1}, rowChanges{unchanged: 1, deleted: 1})
	f.check(t, "EXISTS(SELECT FROM osm_ways WHERE osm_id=1)")
	step("b", rowChanges{unchanged: 1, deleted: 1}, rowChanges{unchanged: 1, deleted: 1})
	f.check(t, "NOT EXISTS(SELECT FROM osm_ways WHERE osm_id=1)")
}

// An unchanged way without a route keeps empty flags. A full replacement
// would enter the default of the column.
func TestUpdateKeepsEmptyRouteFlags(t *testing.T) {
	f := newUpdateFixture(t)
	f.fill(t, osmtables.All()[0], 1, 2)
	f.update(t, "sample")
	f.exec(t, "UPDATE osm_ways SET is_cycleroute=NULL, is_hikeroute=NULL; UPDATE staging_sample.osm_ways SET name='new' WHERE osm_id=2")
	if _, err := updateRegion(t.Context(), f.publisher, "sample", "staging_sample", "", nil); err != nil {
		t.Fatal(err)
	}
	f.check(t, "(SELECT bool_and((is_cycleroute IS NULL)=(osm_id=1) AND (is_hikeroute IS NULL)=(osm_id=1)) FROM osm_ways)")
}

// during starts an update of the region and calls meanwhile once every table
// is compared and nothing is written yet. It changes every way of the file.
func (f updateFixture) during(t *testing.T, job string, meanwhile func(ctx context.Context, release, cancel func())) (*regionUpdate, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	// The first write removes changed ways.
	f.exec(t, "UPDATE staging_sample.osm_ways SET ref='during'")
	blocker, err := f.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release := func() { _ = blocker.Rollback(context.Background()) }
	defer release()
	if _, err := blocker.Exec(ctx, "SELECT FROM osm_ways FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	type result struct {
		update *regionUpdate
		err    error
	}
	done := make(chan result, 1)
	go func() {
		u, err := updateRegion(ctx, f.publisher, "sample", "staging_sample", job, nil)
		done <- result{u, err}
	}()
	f.waitBlockedBy(t, ctx, blocker.Conn().PgConn().PID())
	meanwhile(ctx, release, cancel)
	release()
	r := <-done
	return r.update, r.err
}

// Another writer touches a row between comparison and removal. A row the
// update would replace makes it start over; the result has no row twice.
func TestUpdateConcurrentWriter(t *testing.T) {
	f := newUpdateFixture(t)
	for _, tc := range []struct {
		name, change string
	}{
		{"updated", "UPDATE osm_pois SET name='stale' WHERE osm_id=2"},
		{"removed", "DELETE FROM osm_pois WHERE osm_id=2"},
	} {
		for _, open := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/open=%t", tc.name, open), func(t *testing.T) {
				f.reset(t)
				for _, table := range fileTables() {
					f.fill(t, table, 1, 3)
				}
				f.update(t, "sample")
				f.exec(t, "UPDATE staging_sample.osm_pois SET name='new' WHERE osm_id=2")
				u, err := f.during(t, "", func(ctx context.Context, release, _ func()) {
					other, err := f.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer other.Rollback(context.Background())
					if _, err := other.Exec(ctx, tc.change); err != nil {
						t.Fatal(err)
					}
					if open {
						release()
						f.waitBlockedBy(t, ctx, other.Conn().PgConn().PID())
					}
					if err := other.Commit(ctx); err != nil {
						t.Fatal(err)
					}
				})
				if err != nil {
					t.Fatal(err)
				}
				if u.compare {
					t.Error("no second attempt")
				}
				f.check(t, "(SELECT array_agg(name ORDER BY osm_id)=ARRAY['name 1','new','name 3'] FROM osm_pois)")
			})
		}
	}
}

// Ways are found by their number, not by their place.
func TestUpdateConcurrentRouteFlag(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(fmt.Sprintf("shared=%t", shared), func(t *testing.T) { checkConcurrentRouteFlag(t, shared) })
	}
}

func checkConcurrentRouteFlag(t *testing.T, shared bool) {
	f := newUpdateFixture(t)
	want := rowChanges{unchanged: 2, deleted: 1, inserted: 1}
	if shared {
		want = rowChanges{unchanged: 2, overwritten: 1}
	}
	for _, table := range fileTables() {
		f.fill(t, table, 1, 3)
	}
	f.update(t, "sample")
	if shared {
		f.exec(t, "INSERT INTO osm_way_regions SELECT osm_id, 'other' FROM osm_ways")
	}
	f.exec(t, "UPDATE staging_sample.osm_ways SET name='new' WHERE osm_id=2")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	other, err := f.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(context.Background())
	if _, err := other.Exec(ctx, "UPDATE osm_ways SET is_hikeroute=true WHERE osm_id=2"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		u, err := updateRegion(ctx, f.publisher, "sample", "staging_sample", "", nil)
		if got := *u.count("osm_ways"); err == nil && (!u.compare || got != want) {
			err = fmt.Errorf("compared=%t %+v, want %+v", u.compare, got, want)
		}
		done <- err
	}()
	f.waitBlockedBy(t, ctx, other.Conn().PgConn().PID())
	if err := other.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	f.check(t, "(SELECT count(*)=3 AND bool_and(name='new' AND length_m IS NOT NULL AND NOT is_hikeroute) FILTER (WHERE osm_id=2) FROM osm_ways)")
}

// A place alone does not identify a row version.
func TestUpdateChecksRowWriter(t *testing.T) {
	f := newUpdateFixture(t)
	f.fill(t, osmtables.All()[1], 1, 3)
	f.update(t, "sample")
	f.exec(t, "UPDATE staging_sample.osm_pois SET name='new' WHERE osm_id=2")
	ctx := t.Context()
	err := importTransaction(ctx, f.publisher, func(tx pgx.Tx) error {
		u := &regionUpdate{region: "sample", staging: "staging_sample", compare: true}
		if err := u.compareTables(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE _stock_osm_pois SET writer='3'"); err != nil {
			return err
		}
		return u.clear(ctx, tx)
	})
	if !errors.Is(err, errNotCompared) {
		t.Fatalf("got %v", err)
	}
}

func TestUpdateStops(t *testing.T) {
	f := newUpdateFixture(t)
	for _, table := range fileTables() {
		f.fill(t, table, 1, 3)
	}
	f.update(t, "sample")
	f.exec(t, "UPDATE staging_sample.osm_pois SET name='new' WHERE osm_id=2")
	before := f.content(t)
	defer f.restoreOwner(t)
	for _, tc := range []struct {
		name, job string
		want      error
	}{
		{"lost job", "UPDATE background_jobs SET worker_id='other'", errJobLost},
		{"cancelled job", "UPDATE background_jobs SET cancel_requested_at=now()", errJobLost},
		// Last, because it closes the connection.
		{"cancelled context", "", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.restoreOwner(t)
			_, err := f.during(t, f.job, func(_ context.Context, _, cancel func()) {
				if tc.job == "" {
					cancel()
				} else {
					f.exec(t, tc.job)
				}
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			compareContent(t, f.content(t), before)
		})
	}
}

// Another transaction locks whole tables, ways first, as a migration does.
func TestUpdateLockOrder(t *testing.T) {
	f := newUpdateFixture(t)
	for _, table := range fileTables() {
		f.fill(t, table, 1, 3)
	}
	f.update(t, "sample")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	other, err := f.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(context.Background())
	if _, err := other.Exec(ctx, "LOCK osm_ways"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := updateRegion(ctx, f.publisher, "sample", "staging_sample", "", nil)
		done <- err
	}()
	f.waitBlockedBy(t, ctx, other.Conn().PgConn().PID())
	for _, table := range osmtables.Names(osmtables.SourceRegion) {
		if table == "osm_route_members" {
			continue // read before the ways, also without a comparison
		}
		if _, err := other.Exec(ctx, "LOCK "+table); err != nil {
			t.Fatal(err)
		}
	}
	if err := other.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// damageValue makes a stored value unreadable by losing the part of it that is
// stored outside its row.
func (f updateFixture) damageValue(t *testing.T, table string) {
	t.Helper()
	f.exec(t, "CREATE EXTENSION IF NOT EXISTS pg_surgery")
	toast := f.texts(t, "SELECT reltoastrelid::regclass::text FROM pg_class WHERE oid=$1::text::regclass", table)[0]
	place := f.texts(t, "SELECT ctid::text FROM "+toast+" LIMIT 1")[0]
	f.exec(t, "SELECT heap_force_kill('"+toast+"'::regclass, ARRAY['"+place+"'::tid])")
}

// damagePage overwrites the first page of the table in its data file.
func (f updateFixture) damagePage(t *testing.T, table string) {
	t.Helper()
	f.exec(t, "CREATE EXTENSION IF NOT EXISTS pg_buffercache; CHECKPOINT")
	path := f.texts(t, "SELECT current_setting('data_directory') || '/' || pg_relation_filepath($1::text::regclass)", table)[0]
	f.exec(t, "COPY (SELECT) TO PROGRAM 'dd if=/dev/urandom of="+path+" bs=8192 count=1 conv=notrunc status=none'")
	f.exec(t, "SELECT pg_buffercache_evict_relation('"+table+"')")
}

// The comparison reads every stored value, a plain replacement does not.
func TestUpdateReplacesDamagedValue(t *testing.T) {
	f := newUpdateFixture(t)
	for _, tc := range []struct {
		name, table, counts string
		shared              bool
	}{
		{"region on the row", "osm_pois", "deleted=3 inserted=3 overwritten=0", false},
		{"own way", "osm_ways", "deleted=3 inserted=3 overwritten=0", false},
		{"shared way", "osm_ways", "deleted=0 inserted=0 overwritten=3", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.reset(t)
			f.checkDamagedValue(t, tc.table, tc.counts, tc.shared)
		})
	}
}

func (f updateFixture) checkDamagedValue(t *testing.T, name, counts string, shared bool) {
	t.Helper()
	i := slices.IndexFunc(osmtables.All(), func(x osmtables.Table) bool { return x.Name == name })
	f.fill(t, osmtables.All()[i], 1, 3)
	f.exec(t, `UPDATE staging_sample.`+name+` SET tags=(SELECT jsonb_object_agg(i,md5(i::text)) FROM generate_series(1,2000) i) WHERE osm_id=1`)
	f.update(t, "sample")
	if shared {
		f.exec(t, "INSERT INTO osm_way_regions SELECT osm_id, 'other' FROM osm_ways")
	}
	want := f.content(t)
	f.damageValue(t, name)
	var pg *pgconn.PgError
	if _, err := f.Pool.Exec(t.Context(), "SELECT md5(tags::text) FROM "+name); !errors.As(err, &pg) || pg.Code != "XX001" {
		t.Fatalf("value still readable: %v", err)
	}
	logged := captureLog(t)
	u, err := updateRegion(t.Context(), f.publisher, "sample", "staging_sample", "", nil)
	if err != nil || u.compare {
		t.Fatalf("%+v %v", u, err)
	}
	compareContent(t, f.content(t), want)
	if line := "table=" + name + " unchanged=0 " + counts + " repeated_without_comparison=true"; !strings.Contains(logged.String(), line) {
		t.Errorf("no line %q in\n%s", line, logged)
	}
}

// A page that also stops the plain replacement leads to the repair of the
// table, and the attempt after it compares again.
func TestUpdateRepairsDamagedPage(t *testing.T) {
	for _, name := range []string{"osm_pois", "osm_ways"} {
		t.Run(name, func(t *testing.T) { checkDamagedPage(t, name) })
	}
}

func checkDamagedPage(t *testing.T, name string) {
	f := newUpdateFixture(t)
	for _, table := range fileTables() {
		f.fill(t, table, 1, 3)
	}
	f.update(t, "sample")
	want, before := f.content(t), f.places(t, "sample")["osm_forests"]
	f.damagePage(t, name)
	if err := f.replaceAll(t, "sample"); !isCorruptionError(err) {
		t.Fatalf("page still readable: %v", err)
	}
	f.merge(t, []string{"ways"}, false, true)
	compareContent(t, f.content(t), want)
	if got := f.places(t, "sample")["osm_forests"]; !slices.Equal(got, before) {
		t.Error("the attempt after the repair did not compare")
	}
}

// Space freed after an update is used by the next one. A lock or a reader
// that keeps the old rows only delays that.
func TestUpdateFreesSpace(t *testing.T) {
	f := newUpdateFixture(t)
	ctx := t.Context()
	f.exec(t, "CREATE EXTENSION IF NOT EXISTS pgstattuple")
	dead := func(table string) (tuples, size int64) {
		t.Helper()
		if err := f.Pool.QueryRow(ctx, "SELECT dead_tuple_count, table_len FROM pgstattuple($1::text::regclass)", table).Scan(&tuples, &size); err != nil {
			t.Fatal(err)
		}
		return tuples, size
	}
	update := func() {
		t.Helper()
		if _, err := updateRegion(ctx, f.publisher, "sample", "staging_sample", "", nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range fileTables() {
		f.fill(t, table, 1, 300)
	}
	update()
	f.finalizeRegionImport(ctx, "sample", nopProgress{})

	reader, err := f.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback(context.Background())
	if _, err := reader.Exec(ctx, "SELECT FROM osm_lifts"); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "UPDATE staging_sample.osm_pois SET name='new'; UPDATE staging_sample.osm_forests SET name='new'")
	update()
	f.finalizeRegionImport(ctx, "sample", nopProgress{})
	if n, _ := dead("osm_pois"); n != 300 {
		t.Fatalf("%d old rows, want 300 while a reader needs them", n)
	}
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	locker, err := f.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Rollback(context.Background())
	if _, err := locker.Exec(ctx, "LOCK osm_pois IN SHARE UPDATE EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	f.vacuumTables(ctx)
	if n, _ := dead("osm_pois"); n != 300 {
		t.Errorf("%d old rows in the locked table, want 300", n)
	}
	if n, _ := dead("osm_forests"); n != 0 {
		t.Errorf("%d old rows after the locked table was skipped", n)
	}
	if err := locker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	conns := f.Pool.AcquireAllIdle(ctx)
	for _, conn := range conns {
		var changed int
		if err := conn.QueryRow(ctx, "SELECT count(*) FROM pg_settings WHERE name IN ('lock_timeout','statement_timeout') AND setting <> reset_val").Scan(&changed); err != nil || changed != 0 {
			t.Errorf("%d timeouts left changed on a pooled connection: %v", changed, err)
		}
		conn.Release()
	}

	// An update without a change frees the rest.
	vacuums := "SELECT relname || ' ' || vacuum_count FROM pg_stat_user_tables WHERE relname=ANY($1) AND schemaname='public' ORDER BY 1"
	before := f.texts(t, vacuums, importNames(""))
	update()
	f.finalizeRegionImport(ctx, "sample", nopProgress{})
	if n, _ := dead("osm_pois"); n != 0 {
		t.Errorf("%d old rows after an update without a change", n)
	}
	for i, after := range f.texts(t, vacuums, importNames("")) {
		if after == before[i] {
			t.Errorf("no space freed in %s", after)
		}
	}

	// Later updates use the space of earlier ones.
	var first int64
	for i := range 5 {
		f.exec(t, "UPDATE staging_sample.osm_pois SET name='version "+strconv.Itoa(i)+"'")
		update()
		f.finalizeRegionImport(ctx, "sample", nopProgress{})
		switch _, size := dead("osm_pois"); {
		case i == 0:
			first = size
		case size != first:
			t.Errorf("update %d: table grew from %d to %d bytes", i, first, size)
		}
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logged
}

// The log has one line per table once an update is committed.
func TestUpdateLog(t *testing.T) {
	f := newUpdateFixture(t)
	for _, table := range fileTables() {
		f.fill(t, table, 1, 3)
	}
	logged := captureLog(t)
	run := func(record recordImport) error {
		logged.Reset()
		_, err := updateRegion(t.Context(), f.publisher, "sample", "staging_sample", "", record)
		return err
	}
	stop := errors.New("stop")
	if err := run(func(context.Context, pgx.Tx) error { return stop }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if strings.Contains(logged.String(), "table updated") {
		t.Errorf("update without a commit logged:\n%s", logged)
	}
	for range 2 {
		if err := run(nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range osmtables.All() {
		if line := "region=sample table=" + table.Name + " unchanged=3 deleted=0 inserted=0 overwritten=0 repeated_without_comparison=false"; strings.Count(logged.String(), line) != 1 {
			t.Errorf("no line %q in\n%s", line, logged)
		}
	}
}
