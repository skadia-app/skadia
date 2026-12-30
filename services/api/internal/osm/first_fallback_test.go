package osm

import (
	"context"
	"errors"
	"testing"
	"time"
)

func (f *firstFixture) merge(t *testing.T, categories []string, wantSwap, wantOK bool) {
	t.Helper()
	r := &capturingReporter{PhaseReporter: &phaseRecorder{}}
	got, ok := f.mergeStagingRegion(t.Context(), f.publisher, "sample", "staging_sample", "", PipelineConfig{JobID: f.job, Categories: categories}, time.Now(), r)
	if got != wantSwap || ok != wantOK || r.failed == ok {
		t.Fatalf("published=%t ok=%t: %s", got, ok, r.message)
	}
	f.check(t, "NOT EXISTS(SELECT FROM pg_namespace WHERE starts_with(nspname,'staging_build_'))")
}

func TestFirstImportFallback(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	// The invalid polygon repairs to a multipolygon. A narrower destination
	// accepts the original but cannot represent the repair, as on old installs.
	f.exec(t, "ALTER TABLE osm_forests ALTER COLUMN geom TYPE geometry(Polygon,4326)")
	f.merge(t, []string{"ways"}, false, true)
	f.finalizeRegionImport(t.Context(), "sample", nopProgress{})
	f.check(t, "(SELECT NOT ST_IsValid(geom) FROM osm_forests) AND (SELECT count(*)=2 FROM osm_ways)")
	f.exec(t, "UPDATE osm_ways SET name='keep'; ALTER TABLE staging_sample.osm_ways DROP COLUMN surface")
	f.merge(t, []string{"ways"}, false, false)
	f.check(t, "(SELECT count(*)=2 AND bool_and(name='keep') FROM osm_ways)")
	f.exec(t, "ALTER TABLE staging_sample.osm_ways ADD COLUMN surface text; UPDATE background_jobs SET worker_id='other'")
	f.merge(t, []string{"ways"}, false, false)
	f.check(t, "(SELECT count(*)=2 AND bool_and(name='keep') FROM osm_ways)")
}

func TestFirstImportMissingRecord(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	f.exec(t, "DELETE FROM osm_import_regions WHERE region_id='sample'")
	f.merge(t, []string{"ways"}, false, false)
	f.check(t, "NOT EXISTS(TABLE osm_ways) AND NOT (SELECT is_called FROM osm_ways_way_id_seq)")
}

func TestFirstImportRestrictedCategories(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	ctx := t.Context()
	// A ferry can also have a road row. No non-ferry way survives.
	f.exec(t, "DELETE FROM staging_sample.osm_ways WHERE osm_id<>2")
	f.merge(t, []string{"routes", "ways"}, false, true)
	f.check(t, "(SELECT count(*)=1 AND bool_and(highway='ferry' AND is_hikeroute AND is_cycleroute) FROM osm_ways) AND (SELECT count(*)=4 FROM osm_route_members)")
	if err := f.ClearRegionData(ctx, "sample", ""); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "DELETE FROM staging_sample.osm_ways WHERE highway<>'ferry'")
	for _, cats := range [][]string{{"routes", "ways"}, {"routes"}} {
		f.merge(t, cats, false, true)
		f.check(t, "(SELECT count(*)=1 AND bool_and(is_hikeroute AND is_cycleroute) FROM osm_ways)")
		if err := f.ClearRegionData(ctx, "sample", ""); err != nil {
			t.Fatal(err)
		}
	}
	f.exec(t, "DELETE FROM staging_sample.osm_ways")
	f.merge(t, []string{"routes"}, false, true)
	f.check(t, "NOT EXISTS(TABLE osm_ways)")
	f.checkRouteMembers(t)
	f.exec(t, `TRUNCATE staging_sample.osm_route_members,staging_sample.osm_routes,staging_sample.osm_forests,staging_sample.osm_pois;
    INSERT INTO staging_sample.osm_ways(osm_id,highway,geom) VALUES (99,'path',ST_GeomFromText('LINESTRING(1 1,1.1 1)',4326))`)
	if err := f.ImportRegionFromStaging(ctx, "staging_sample", "second"); err != nil {
		t.Fatal(err)
	}
	if err := EnrichRouteMembership(ctx, f.Pool, ""); err != nil {
		t.Fatal(err)
	}
	f.check(t, "(SELECT is_hikeroute AND is_cycleroute FROM osm_ways WHERE osm_id=99) AND (SELECT count(*)=4 FROM osm_route_members)")
	// An update must still merge even when another region shares the way.
	f.merge(t, []string{"ways"}, false, true)
	f.check(t, "(SELECT count(*)=2 FROM osm_way_regions WHERE osm_id=99)")
}

func TestFirstImportUnsupportedTables(t *testing.T) {
	f := newFirstFixture(t)
	ctx := t.Context()
	for _, ddl := range []string{
		"ALTER TABLE osm_ways ENABLE ROW LEVEL SECURITY",
		"ALTER TABLE osm_lifts ALTER COLUMN name TYPE varchar(3)",
		"CREATE POLICY visible ON osm_ways USING (true)",
		"CREATE TABLE child () INHERITS (osm_ways)",
		"CREATE STATISTICS more ON name,highway FROM osm_ways",
		"CREATE RULE noop AS ON DELETE TO osm_ways DO INSTEAD NOTHING",
		"CREATE TABLE dependent (ref bigint REFERENCES osm_ways(id))",
		"ALTER TABLE osm_ways ADD FOREIGN KEY (osm_id) REFERENCES osm_ways(id)",
		"CREATE TRIGGER test BEFORE INSERT ON osm_ways FOR EACH ROW EXECUTE FUNCTION suppress_redundant_updates_trigger()",
	} {
		t.Run(ddl, func(t *testing.T) {
			tx, err := f.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(ctx, ddl); err != nil {
				t.Fatal(err)
			}
			if _, err := readImportCatalog(ctx, tx, "public"); !errors.Is(err, errUseMerge) {
				t.Fatal(err)
			}
		})
	}
}

func TestFirstImportUnusualRouteDefaults(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	f.exec(t, "ALTER TABLE osm_ways ALTER COLUMN is_cycleroute DROP DEFAULT; DELETE FROM staging_sample.osm_route_members")
	f.merge(t, []string{"ways"}, false, true)
	f.check(t, "(SELECT count(*)=2 AND bool_and(is_cycleroute IS NULL) FROM osm_ways)")
}

func TestFirstImportRequiresAssignmentCast(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	// boolean::integer is valid, but INSERT cannot assign a boolean to
	// an integer. The import must fail exactly as a regular merge would.
	f.exec(t, "ALTER TABLE osm_ways ALTER COLUMN segregated TYPE integer USING segregated::integer")
	f.merge(t, []string{"ways"}, false, false)
	f.check(t, "NOT EXISTS(TABLE osm_ways)")
}
