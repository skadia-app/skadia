package osm

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// A nonempty staging schema has already been checked and locked by the
// caller. Removal is the same operation with no incoming rows.
func replaceRegion(ctx context.Context, tx pgx.Tx, region, staging string) error {
	if region == "" {
		return errors.New("empty region is reserved for unknown route origins")
	}
	routes := "SELECT osm_id FROM osm_route_regions WHERE region_id = $1"
	if staging != "" {
		routes += " UNION SELECT osm_id FROM " + staging + ".osm_routes"
	}
	if _, err := tx.Exec(ctx, "CREATE TEMP TABLE _affected_routes ON COMMIT DROP AS "+routes, region); err != nil {
		return fmt.Errorf("collect affected routes: %w", err)
	}
	if _, err := tx.Exec(ctx, "ANALYZE _affected_routes"); err != nil {
		return err
	}
	if err := clearRegionData(ctx, tx, region); err != nil {
		return err
	}
	if staging != "" {
		if err := importRegionFromStaging(ctx, tx, staging, region); err != nil {
			return err
		}
	}
	return cleanRouteSources(ctx, tx)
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
