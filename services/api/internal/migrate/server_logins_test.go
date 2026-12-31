package migrate

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
)

// mapTables are the tables that imports and repairs replace.
var mapTables = strings.Fields(`dem.raster_tiles osm_boundaries osm_country_boundary_cells osm_country_boundary_edges
	osm_forests osm_glaciers osm_landuse osm_lifts osm_piste_areas osm_pistes osm_pois osm_railways osm_route_members
	osm_route_regions osm_routes osm_waters osm_waterways osm_way_regions osm_ways osm_wetlands`)

// owners returns the owner of every map table and of every schema and copy
// that an interrupted import can leave.
func owners(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	return textRows(t, pool, `SELECT c.oid::regclass::text,pg_get_userbyid(relowner)::text FROM pg_class c
        WHERE c.oid=ANY($1::text[]::regclass[]) OR relkind='r' AND (relname LIKE '%\_repair' OR starts_with(relnamespace::regnamespace::text,'staging_'))
        UNION ALL SELECT 'schema '||nspname,pg_get_userbyid(nspowner)::text FROM pg_namespace WHERE starts_with(nspname,'staging_')`, mapTables)
}

func TestServerLogins(t *testing.T) {
	pool := installedPool(t)
	ctx := t.Context()
	setup := func(t *testing.T) {
		t.Helper()
		if err := RunWithServerLogins(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	var owner string
	if err := pool.QueryRow(ctx, "SELECT current_user").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	mapLogin := dbrole.ForDatabase(dbrole.MapWork, pool.Config().ConnConfig.Database)
	handedOver := map[string]string{}
	for _, name := range mapTables {
		handedOver[name] = mapLogin
	}
	// An installation without the logins stays as it was, whatever its map
	// tables are called.
	if created := textRows(t, pool, "SELECT dbrole::text,'' FROM skadia_rules.logins JOIN pg_roles ON rolname=dbrole"); len(created) != 0 {
		t.Fatalf("the migration created %v", created)
	}
	grants, rules := startupGrants(t, pool), ruleSnapshot(t, pool)
	execRuleSQL(t, pool, `CREATE SCHEMA staging_sample; CREATE TABLE staging_sample.osm_ways(id int); CREATE TABLE osm_ways_repair(id int); CREATE TABLE gear_repair(id int, source_region text);
        CREATE SCHEMA staging_operator; CREATE TABLE staging_operator.notes(id int)`)
	setup(t)

	t.Run("owned tables", func(t *testing.T) {
		if len(mapTables) != 20 {
			t.Fatal("expected 20 tables")
		}
		want := map[string]string{"schema staging_sample": mapLogin, "staging_sample.osm_ways": mapLogin, "osm_ways_repair": mapLogin, "gear_repair": owner,
			"schema staging_operator": owner, "staging_operator.notes": owner}
		maps.Copy(want, handedOver)
		requireSame(t, "owners", owners(t, pool), want)
	})
	execRuleSQL(t, pool, "DROP SCHEMA staging_sample, staging_operator CASCADE; DROP TABLE osm_ways_repair, gear_repair")

	t.Run("repeated and concurrent setup", func(t *testing.T) {
		state := func() []string {
			return append(ruleSnapshot(t, pool), slices.Sorted(maps.Values(textRows(t, pool, "SELECT rolname::text,rolname||xmin::text||coalesce(rolpassword,'') FROM pg_authid WHERE shobj_description(oid,'pg_authid')='Skadia database role for '||current_database()")))...)
		}
		before := state()
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				if err := RunWithServerLogins(ctx, pool); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		for _, line := range state() {
			if !slices.Contains(before, line) {
				t.Errorf("a further setup changed the installation: %s", line)
			}
		}
	})

	t.Run("table in use", func(t *testing.T) {
		execRuleSQL(t, pool, "ALTER TABLE osm_ways OWNER TO "+owner)
		reader, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reader.Exec(ctx, "SELECT FROM osm_ways"); err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(700*time.Millisecond, func() { _ = reader.Rollback(context.Background()) })
		setup(t)
		requireSame(t, "owners", owners(t, pool), handedOver)
	})

	// The setup of an earlier version does not know what a newer one wants.
	t.Run("older setup", func(t *testing.T) {
		execRuleSQL(t, pool, "UPDATE schema_migrations SET version=version+1; ALTER TABLE osm_ways OWNER TO "+owner)
		before := owners(t, pool)
		setup(t)
		requireSame(t, "owners", owners(t, pool), before)
		execRuleSQL(t, pool, "UPDATE schema_migrations SET version=version-1")
		setup(t)
		requireSame(t, "owners", owners(t, pool), handedOver)
	})

	// The way back returns the tables and removes the logins.
	t.Run("back and forward", func(t *testing.T) {
		at := slices.IndexFunc(all, func(m embeddedMigration) bool { return strings.HasSuffix(m.name, "_server_logins.up.sql") })
		if at < 1 {
			t.Fatal("no migration")
		}
		down, err := os.ReadFile(filepath.Join("migrations", strings.TrimSuffix(all[at].name, ".up.sql")+".down.sql"))
		if err != nil {
			t.Fatal(err)
		}
		execRuleSQL(t, pool, string(down))
		execRuleSQL(t, pool, "UPDATE schema_migrations SET version=$1", all[at-1].version)
		if err := Run(ctx, pool); err != nil {
			t.Fatal(err)
		}
		requireSame(t, "rights without the logins", startupGrants(t, pool), grants)
		if !slices.Equal(ruleSnapshot(t, pool), rules) {
			t.Error("the rules differ after the way back and forward")
		}
		setup(t)
	})
}
