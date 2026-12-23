package osm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// sanitizeStagingSchema validates a staging schema name contains only safe characters.
// [I5] SQL injection defense — only alphanumeric + underscore allowed.
var validSchemaRe = regexp.MustCompile(`^[a-zA-Z0-9_]+$`)

// stagingSchemaPrefix starts the name of every staging schema an import
// creates.
const stagingSchemaPrefix = "staging_"

// StagingSchema returns the name of the staging schema the import of
// regionID writes to. The error reports a name that would not be a plain
// identifier; the name is returned with it for messages only.
func StagingSchema(regionID string) (string, error) {
	name := stagingSchemaPrefix + strings.ReplaceAll(regionID, "-", "_")
	if !validSchemaRe.MatchString(name) {
		return name, fmt.Errorf("invalid staging schema name %q for region %q", name, regionID)
	}
	return name, nil
}

// DropStagingSchema drops the staging schema of regionID, if any. An import
// that was killed leaves its schema (with the slim middle tables) behind;
// the next import of the region replaces it, a removal of the region drops
// it here.
func (p *Pipeline) DropStagingSchema(ctx context.Context, regionID string) error {
	name, err := StagingSchema(regionID)
	if err != nil {
		return err
	}
	if _, err := p.Pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+name+" CASCADE"); err != nil {
		return fmt.Errorf("drop staging schema %s: %w", name, err)
	}
	return nil
}

// DropStagingSchemas drops every staging schema in the database and returns
// their names. The caller guarantees that no import runs: the schemas are
// what killed imports left behind.
func (p *Pipeline) DropStagingSchemas(ctx context.Context) ([]string, error) {
	rows, err := p.Pool.Query(ctx, `SELECT nspname FROM pg_namespace WHERE starts_with(nspname, $1) ORDER BY nspname`,
		stagingSchemaPrefix)
	if err != nil {
		return nil, fmt.Errorf("list staging schemas: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list staging schemas: %w", err)
	}
	var dropped []string
	var errs []error
	for _, name := range names {
		if !validSchemaRe.MatchString(name) {
			continue
		}
		if _, err := p.Pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+name+" CASCADE"); err != nil {
			errs = append(errs, fmt.Errorf("drop staging schema %s: %w", name, err))
			continue
		}
		dropped = append(dropped, name)
	}
	return dropped, errors.Join(errs...)
}

// querier abstracts pgxpool.Pool and pgx.Tx so that ClearRegionData / ImportRegionFromStaging
// can run either standalone or inside a transaction.
type querier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ClearRegionData removes all OSM data associated with a specific region.
// Junction tables (osm_way_regions, osm_route_regions) track ownership — orphaned
// ways/routes (no remaining region) are cleaned up afterward.
func (p *Pipeline) ClearRegionData(ctx context.Context, regionID string) error {
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin clear region transaction: %w", err)
	}
	defer tx.Rollback(context.Background())

	if err := clearRegionData(ctx, tx, regionID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit clear region transaction: %w", err)
	}
	return nil
}

func clearRegionData(ctx context.Context, q querier, regionID string) error {
	slog.Info("osm import: clearing region data", "region", regionID)

	// Step 1: Collect osm_ids that will be orphaned (region-exclusive ways/routes).
	// Do this BEFORE deleting junction entries, so we know which IDs to target.
	// A way is region-exclusive if it belongs ONLY to this region (no other region owns it).
	// Using TEMP tables to avoid scanning the entire osm_ways/osm_routes tables later.
	if _, err := q.Exec(ctx, `DROP TABLE IF EXISTS pg_temp._clear_way_ids`); err != nil {
		return fmt.Errorf("drop temp _clear_way_ids: %w", err)
	}
	if _, err := q.Exec(ctx, `CREATE TEMP TABLE _clear_way_ids ON COMMIT DROP AS
		SELECT wr.osm_id FROM osm_way_regions wr
		WHERE wr.region_id = $1
		  AND NOT EXISTS (
			SELECT 1 FROM osm_way_regions wr2
			WHERE wr2.osm_id = wr.osm_id AND wr2.region_id != $1
		  )`, regionID); err != nil {
		return fmt.Errorf("clear osm_way_regions: %w", err)
	}
	if _, err := q.Exec(ctx, `DROP TABLE IF EXISTS pg_temp._clear_route_ids`); err != nil {
		return fmt.Errorf("drop temp _clear_route_ids: %w", err)
	}
	if _, err := q.Exec(ctx, `CREATE TEMP TABLE _clear_route_ids ON COMMIT DROP AS
		SELECT rr.osm_id FROM osm_route_regions rr
		WHERE rr.region_id = $1
		  AND NOT EXISTS (
			SELECT 1 FROM osm_route_regions rr2
			WHERE rr2.osm_id = rr.osm_id AND rr2.region_id != $1
		  )`, regionID); err != nil {
		return fmt.Errorf("clear osm_route_regions: %w", err)
	}

	// Step 2: Delete route_way_members for orphaned routes AND orphaned ways.
	// Must happen BEFORE deleting the routes/ways themselves, using the collected IDs.
	// Two targeted deletes using pre-collected temp tables — no full table scan.
	if _, err := q.Exec(ctx, `DELETE FROM osm_route_way_members m
		WHERE m.route_osm_id IN (SELECT osm_id FROM _clear_route_ids)`); err != nil {
		return fmt.Errorf("clear osm_route_way_members: %w", err)
	}
	if _, err := q.Exec(ctx, `DELETE FROM osm_route_way_members m
		WHERE m.way_osm_id IN (SELECT osm_id FROM _clear_way_ids)`); err != nil {
		return fmt.Errorf("clear osm_route_way_members: %w", err)
	}

	// Step 3: Remove region ownership from junction tables.
	for _, jt := range []string{"osm_way_regions", "osm_route_regions"} {
		if _, err := q.Exec(ctx,
			fmt.Sprintf("DELETE FROM %s WHERE region_id = $1", jt), regionID); err != nil {
			return fmt.Errorf("clear %s: %w", jt, err)
		}
	}

	// Step 4: Delete orphaned ways/routes using the pre-collected IDs (not full table scan).
	if _, err := q.Exec(ctx, `DELETE FROM osm_ways w WHERE w.osm_id IN (SELECT osm_id FROM _clear_way_ids)`); err != nil {
		return fmt.Errorf("clear osm_ways: %w", err)
	}
	if _, err := q.Exec(ctx, `DELETE FROM osm_routes r WHERE r.osm_id IN (SELECT osm_id FROM _clear_route_ids)`); err != nil {
		return fmt.Errorf("clear osm_routes: %w", err)
	}

	// Step 5: All tables with source_region.
	for _, table := range []string{
		"osm_pois", "osm_forests", "osm_boundaries", "osm_landuse",
		"osm_railways", "osm_waterways", "osm_waters", "osm_glaciers",
		"osm_wetlands", "osm_pistes", "osm_piste_areas", "osm_lifts",
	} {
		if _, err := q.Exec(ctx,
			fmt.Sprintf("DELETE FROM %s WHERE source_region = $1", table), regionID); err != nil {
			return fmt.Errorf("clear %s: %w", table, err)
		}
	}

	// Temp tables are dropped on commit (ON COMMIT DROP).
	slog.Info("osm import: region data cleared", "region", regionID)
	return nil
}

// ImportRegionFromStaging copies data from the staging schema into public tables.
// [C1] Column names are read dynamically from information_schema.columns (intersection
// of staging and public schema columns). Hardcoded column lists are forbidden.
// osm_ways/osm_routes: INSERT + junction table registration.
// All others: INSERT with source_region.
func (p *Pipeline) ImportRegionFromStaging(ctx context.Context, stagingSchema, regionID string) error {
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin staging import transaction: %w", err)
	}
	defer tx.Rollback(context.Background())

	if err := importRegionFromStaging(ctx, tx, stagingSchema, regionID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit staging import transaction: %w", err)
	}
	return nil
}

func importRegionFromStaging(ctx context.Context, q querier, stagingSchema, regionID string) error {
	slog.Info("osm import: importing from staging", "region", regionID, "schema", stagingSchema)

	// [I5] Validate staging schema name
	if !validSchemaRe.MatchString(stagingSchema) {
		return fmt.Errorf("invalid staging schema name: %q", stagingSchema)
	}

	// getStagingColumns returns the intersection of columns in both staging and public schemas.
	// Sequence-backed (nextval) and identity columns on public (e.g. public.osm_pois.id,
	// public.osm_ways.way_id) are always excluded so PostgreSQL generates fresh PK/sequence values
	// instead of copying non-unique osm2pgsql staging IDs (e.g. osm_pois type='any' node/way IDs).
	// excludeCols provides explicit defense-in-depth exclusions (e.g. way_id on osm_ways).
	getStagingColumns := func(table string, excludeCols ...string) ([]string, error) {
		rows, err := q.Query(ctx, `
			SELECT s.column_name
			FROM information_schema.columns s
			JOIN information_schema.columns p
			  ON p.table_schema = 'public' AND p.table_name = s.table_name AND p.column_name = s.column_name
			WHERE s.table_schema = $1 AND s.table_name = $2
			  AND ($3::text[] IS NULL OR s.column_name != ALL($3))
			  AND COALESCE(p.column_default, '') NOT LIKE 'nextval(%'
			  AND p.is_identity = 'NO'
			ORDER BY s.ordinal_position`, stagingSchema, table, excludeCols)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var cols []string
		for rows.Next() {
			var col string
			if err := rows.Scan(&col); err != nil {
				return nil, err
			}
			cols = append(cols, col)
		}
		return cols, rows.Err()
	}

	// === osm_ways: dynamic columns, ON CONFLICT to enforce unique osm_id ===
	// Migration 000195 added a UNIQUE constraint on osm_id. Border ways from
	// multi-region imports are resolved by keeping the latest import (DO UPDATE).
	// DISTINCT ON (osm_id) ... ORDER BY osm_id, ctid DESC collapses any
	// intra-staging Lua duplicates (e.g. highway+ferry on the same osm_id)
	// before ON CONFLICT DO UPDATE so PostgreSQL never raises SQLSTATE 21000.
	// The outer ORDER BY geom restores the spatial order that the deduplication
	// destroys: neighbouring ways share heap pages, so bounding-box and
	// nearest-way reads touch fewer of them.
	wayCols, err := getStagingColumns("osm_ways", "way_id")
	if err != nil {
		return fmt.Errorf("get way columns: %w", err)
	}
	if len(wayCols) > 0 {
		colList := strings.Join(wayCols, ", ")

		// Build ON CONFLICT update set: all columns except osm_id (conflict key).
		var updateParts []string
		for _, col := range wayCols {
			if col != "osm_id" {
				updateParts = append(updateParts, col+" = EXCLUDED."+col)
			}
		}
		updateParts = append(updateParts, "length_m = EXCLUDED.length_m")
		onConflict := strings.Join(updateParts, ", ")

		_, err = q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO public.osm_ways (%s, length_m)
			SELECT %s, ST_Length(geom::geography)
			FROM (
				SELECT DISTINCT ON (osm_id) %s
				FROM %s.osm_ways
				ORDER BY osm_id, ctid DESC
			) latest
			ORDER BY geom
			ON CONFLICT (osm_id) DO UPDATE SET %s
		`, colList, colList, colList, stagingSchema, onConflict))
		if err != nil {
			return fmt.Errorf("import osm_ways: %w", err)
		}

		// Register region ownership in the junction table.
		_, err = q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO public.osm_way_regions (osm_id, region_id)
			SELECT DISTINCT osm_id, $1 FROM %s.osm_ways
			ON CONFLICT DO NOTHING
		`, stagingSchema), regionID)
		if err != nil {
			return fmt.Errorf("import osm_way_regions: %w", err)
		}
	}

	// === osm_routes: dynamic columns, NO ON CONFLICT ===
	routeCols, err := getStagingColumns("osm_routes")
	if err != nil {
		return fmt.Errorf("get route columns: %w", err)
	}
	if len(routeCols) > 0 {
		routeColList := strings.Join(routeCols, ", ")

		_, err = q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO public.osm_routes (%s) SELECT %s FROM %s.osm_routes
		`, routeColList, routeColList, stagingSchema))
		if err != nil {
			return fmt.Errorf("import osm_routes: %w", err)
		}

		_, err = q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO public.osm_route_regions (osm_id, region_id)
			SELECT DISTINCT osm_id, $1 FROM %s.osm_routes
			ON CONFLICT DO NOTHING
		`, stagingSchema), regionID)
		if err != nil {
			return fmt.Errorf("import osm_route_regions: %w", err)
		}
	}

	// [C2] osm_route_way_members: clean stale memberships for this region's routes,
	// then re-insert current memberships from staging.
	// Routes were just cleared and re-inserted above, so staging contains the authoritative set.
	routeMemberCols, err := getStagingColumns("osm_route_way_members")
	if err != nil {
		return fmt.Errorf("get osm_route_way_members columns: %w", err)
	}
	if len(routeMemberCols) > 0 {
		var deleteSQL string
		if len(routeCols) > 0 {
			deleteSQL = fmt.Sprintf(`
				DELETE FROM osm_route_way_members m
				WHERE m.route_osm_id IN (
					SELECT osm_id FROM %s.osm_routes
					UNION
					SELECT route_osm_id FROM %s.osm_route_way_members
				)`, stagingSchema, stagingSchema)
		} else {
			deleteSQL = fmt.Sprintf(`
				DELETE FROM osm_route_way_members m
				WHERE m.route_osm_id IN (
					SELECT DISTINCT route_osm_id FROM %s.osm_route_way_members
				)`, stagingSchema)
		}
		if _, err := q.Exec(ctx, deleteSQL); err != nil {
			return fmt.Errorf("clear osm_route_way_members: %w", err)
		}

		// Plain INSERT with DISTINCT — the C2-DELETE above already removed all
		// memberships for routes in this staging set, so no cross-region dedup needed.
		// DISTINCT guards against staging-internal duplicates (osm2pgsql can produce
		// duplicate relation members for forward+backward traversal of the same way).
		// DO NOT use ON CONFLICT — there is no unique constraint (by design: border
		// regions with different data dates produce legitimate duplicate tuples that
		// are resolved by "newest import wins" via the C2-DELETE-then-INSERT pattern).
		// DO NOT use WHERE NOT EXISTS — causes sequential scans on 50M+ row table (9h hang).
		rmColList := strings.Join(routeMemberCols, ", ")
		if _, err := q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO public.osm_route_way_members (%s)
			SELECT DISTINCT %s FROM %s.osm_route_way_members
		`, rmColList, rmColList, stagingSchema)); err != nil {
			return fmt.Errorf("import osm_route_way_members: %w", err)
		}
	}

	// === All other tables: dynamic columns + source_region ===
	otherTables := []string{
		"osm_pois", "osm_forests", "osm_boundaries", "osm_landuse",
		"osm_railways", "osm_waterways", "osm_waters", "osm_glaciers",
		"osm_wetlands", "osm_pistes", "osm_piste_areas", "osm_lifts",
	}
	for _, table := range otherTables {
		cols, err := getStagingColumns(table)
		if err != nil {
			return fmt.Errorf("get %s columns: %w", table, err)
		}
		if len(cols) == 0 {
			continue
		}
		cl := strings.Join(cols, ", ")
		if _, err := q.Exec(ctx, fmt.Sprintf(
			"INSERT INTO public.%s (%s, source_region) SELECT %s, $1 FROM %s.%s",
			table, cl, cl, stagingSchema, table), regionID); err != nil {
			return fmt.Errorf("import %s: %w", table, err)
		}
	}

	slog.Info("osm import: staging import complete", "region", regionID)
	return nil
}
