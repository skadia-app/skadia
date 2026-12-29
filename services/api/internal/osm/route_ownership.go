package osm

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// A nonempty staging schema has already been checked and locked by the
// caller. Removal is the same operation with no incoming rows.
func replaceRegion(ctx context.Context, tx pgx.Tx, region, staging string) error {
	if region == "" {
		return errors.New("empty region is reserved for unknown route origins")
	}
	// Ownership joins can spill a large part of the neighbouring regions
	// to disk during removal. Use the same bounded budget as enrichment,
	// local to this transaction on the import connection.
	var shared int64
	if err := tx.QueryRow(ctx, "SELECT pg_size_bytes(current_setting('shared_buffers'))").Scan(&shared); err != nil {
		return fmt.Errorf("read route memory budget: %w", err)
	}
	if tuning := routeWorkMem(shared); tuning != "" {
		if err := dbaccount.SetLocal(ctx, tx, "work_mem", tuning); err != nil {
			return fmt.Errorf("set route memory budget: %w", err)
		}
	}
	routes := "SELECT osm_id FROM osm_route_regions WHERE region_id = $1"
	if staging != "" {
		routes += " UNION SELECT osm_id FROM " + staging + ".osm_routes"
	}
	if _, err := tx.Exec(ctx, "CREATE TEMP TABLE _affected_routes ON COMMIT DROP AS "+routes, region); err != nil {
		return fmt.Errorf("collect affected routes: %w", err)
	}
	if _, err := tx.Exec(ctx, `ANALYZE _affected_routes;
		CREATE TEMP TABLE _previous_route_ways ON COMMIT DROP AS `+affectedMembers+`;
		ANALYZE _previous_route_ways`); err != nil {
		return fmt.Errorf("collect previous route members: %w", err)
	}
	if err := clearRegionData(ctx, tx, region); err != nil {
		return err
	}
	if staging != "" {
		if err := importRegionFromStaging(ctx, tx, staging, region); err != nil {
			return err
		}
	}
	if err := cleanRouteSources(ctx, tx); err != nil {
		return err
	}
	return refreshAffectedWays(ctx, tx, staging)
}

const affectedMembers = `SELECT m.way_osm_id FROM osm_route_members m
	JOIN _affected_routes a ON a.osm_id=m.route_osm_id`

// The staging file also identifies rewritten ways whose only route is
// supplied by a neighbour, or whose last flag outlived its membership.
func refreshAffectedWays(ctx context.Context, tx pgx.Tx, staging string) error {
	targets := `WITH affected AS (
		SELECT way_osm_id FROM _previous_route_ways
		UNION ` + affectedMembers
	if staging != "" {
		targets += `
		UNION SELECT m.way_osm_id FROM ` + staging + `.osm_ways s
			JOIN osm_route_members m ON m.way_osm_id=s.osm_id
		UNION SELECT w.osm_id FROM ` + staging + `.osm_ways s
			JOIN osm_ways w USING (osm_id) WHERE ` + hasRouteFlags
	}
	targets += ") "
	// The empty route contributes false for a former member even when
	// there are no remaining statements about that way.
	best := routeFlags("", `AND m.way_osm_id IN (SELECT way_osm_id FROM affected)
		UNION ALL SELECT way_osm_id, '', NULL FROM affected`)
	if _, err := tx.Exec(ctx, targets+updateRouteFlags(best, "")); err != nil {
		return fmt.Errorf("refresh affected route memberships: %w", err)
	}
	return nil
}

// Keep the unknown source until the last owner has supplied its own
// route. A missing owner never keeps a named source alive. Apply the same
// decision to both tables, including members without a matching route row.
func cleanRouteSources(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `
		CREATE TEMP TABLE _route_sources ON COMMIT DROP AS
		SELECT o.osm_id, o.region_id AS source_region
		FROM _affected_routes a JOIN osm_route_regions o USING (osm_id)
		UNION
		SELECT o.osm_id, ''
		FROM _affected_routes a JOIN osm_route_regions o USING (osm_id)
		WHERE NOT EXISTS (SELECT FROM osm_routes r
			WHERE r.osm_id=o.osm_id AND r.source_region=o.region_id);
		ANALYZE _route_sources`)
	if err != nil {
		return fmt.Errorf("collect remaining route sources: %w", err)
	}
	for _, entry := range osmtables.All() {
		if entry.RouteID == "" {
			continue
		}
		if _, err := tx.Exec(ctx, `DELETE FROM `+entry.Name+` r
			USING _affected_routes a
			WHERE r.`+entry.RouteID+`=a.osm_id AND NOT EXISTS (
				SELECT FROM _route_sources s WHERE s.osm_id=r.`+entry.RouteID+` AND s.source_region=r.source_region)`); err != nil {
			return fmt.Errorf("clean %s: %w", entry.Name, err)
		}
	}
	return nil
}
