package osm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// sanitizeStagingSchema validates a staging schema name contains only safe characters.
// [I5] SQL injection defense — only alphanumeric + underscore allowed.
var validSchemaRe = regexp.MustCompile(`^[a-zA-Z0-9_]+$`)

// stagingSchemaPrefix starts the name of every staging schema an import
// creates.
const stagingSchemaPrefix = "staging_"

var errDropBusy = errors.New("import cleanup lock busy")

// Each schema gets an independent budget so one backup reader cannot
// prevent cleanup of other schemas. Keep SET LOCAL and DROP atomic.
func dropImportObjects(ctx context.Context, db querier, ddl string) error {
	ctx, cancel := context.WithTimeout(ctx, privateLockBudget+5*time.Second)
	defer cancel()
	deadline := time.Now().Add(privateLockBudget)
	_, err := db.Exec(ctx, privateTimeouts+ddl)
	if pg, ok := errors.AsType[*pgconn.PgError](err); ok && serverError(pg) &&
		(isLockTimeout(err) || budgetExpired(err, deadline)) {
		return fmt.Errorf("%w: %w", errDropBusy, err)
	}
	return err
}

func (p *Pipeline) dropStaging(ctx context.Context, name string) error {
	if err := dropImportObjects(ctx, p.Pool, "DROP SCHEMA IF EXISTS "+name+" CASCADE"); err != nil {
		return fmt.Errorf("drop staging schema %s: %w", name, err)
	}
	return nil
}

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
	return p.dropStaging(ctx, name)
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
		if err := p.dropStaging(ctx, name); err != nil {
			errs = append(errs, err)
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
// Ways remain while any region owns them. Routes retain each owner's rows.
func (p *Pipeline) ClearRegionData(ctx context.Context, regionID string) error {
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin clear region transaction: %w", err)
	}
	defer tx.Rollback(context.Background())

	if err := replaceRegion(ctx, tx, regionID, ""); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit clear region transaction: %w", err)
	}
	return nil
}

func clearRegionData(ctx context.Context, q querier, regionID string) error {
	slog.Info("osm import: clearing region data", "region", regionID)

	// Only remove ways exclusive to the departing region.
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
	for _, jt := range osmtables.Names(osmtables.Junction) {
		if _, err := q.Exec(ctx,
			fmt.Sprintf("DELETE FROM %s WHERE region_id = $1", jt), regionID); err != nil {
			return fmt.Errorf("clear %s: %w", jt, err)
		}
	}

	if _, err := q.Exec(ctx, `DELETE FROM osm_ways w WHERE w.osm_id IN (SELECT osm_id FROM _clear_way_ids)`); err != nil {
		return fmt.Errorf("clear osm_ways: %w", err)
	}
	for _, table := range osmtables.Names(osmtables.SourceRegion) {
		if _, err := q.Exec(ctx,
			fmt.Sprintf("DELETE FROM %s WHERE source_region = $1", table), regionID); err != nil {
			return fmt.Errorf("clear %s: %w", table, err)
		}
	}

	// Temp tables are dropped on commit (ON COMMIT DROP).
	slog.Info("osm import: region data cleared", "region", regionID)
	return nil
}

// ImportRegionFromStaging replaces one region from its locked staging tables.
func (p *Pipeline) ImportRegionFromStaging(ctx context.Context, stagingSchema, regionID string) error {
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin staging import transaction: %w", err)
	}
	defer tx.Rollback(context.Background())

	if err := lockStaging(ctx, tx, stagingSchema); err != nil {
		return err
	}
	if err := replaceRegion(ctx, tx, regionID, stagingSchema); err != nil {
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

	// === osm_ways: dynamic columns, ON CONFLICT to enforce unique osm_id ===
	// Migration 000195 added a UNIQUE constraint on osm_id. Border ways from
	// multi-region imports are resolved by keeping the latest import (DO UPDATE).
	// DISTINCT ON collapses duplicates before ON CONFLICT DO UPDATE (SQLSTATE
	// 21000). Prefer the ferry over the road regardless of physical order.
	// The outer ORDER BY geom restores the spatial order that the deduplication
	// destroys: neighbouring ways share heap pages, so bounding-box and
	// nearest-way reads touch fewer of them.
	wayCols, err := commonColumns(ctx, q, stagingSchema, "osm_ways")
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
			%s
			ON CONFLICT (osm_id) DO UPDATE SET %s
		`, colList, wayRows(stagingSchema, colList, false), onConflict))
		if err != nil {
			return fmt.Errorf("import osm_ways: %w", err)
		}

		// Register region ownership in the junction table.
		_, err = q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO public.osm_way_regions (osm_id, region_id)
			%s
			ON CONFLICT DO NOTHING
		`, regionRows(stagingSchema, "osm_ways")), regionID)
		if err != nil {
			return fmt.Errorf("import osm_way_regions: %w", err)
		}
	}

	// === All other tables: dynamic columns + source_region ===
	for _, table := range osmtables.Names(osmtables.SourceRegion) {
		cols, err := commonColumns(ctx, q, stagingSchema, table)
		if err != nil {
			return fmt.Errorf("get %s columns: %w", table, err)
		}
		if len(cols) == 0 {
			continue
		}
		cl := strings.Join(cols, ", ")
		if _, err := q.Exec(ctx, fmt.Sprintf(
			"INSERT INTO public.%s (%s, source_region) %s",
			table, cl, sourceRows(stagingSchema, table, cols, false)), regionID); err != nil {
			return fmt.Errorf("import %s: %w", table, err)
		}
		if table == "osm_routes" {
			if _, err := q.Exec(ctx, `INSERT INTO public.osm_route_regions (osm_id, region_id) `+
				regionRows(stagingSchema, "osm_routes")+" ON CONFLICT DO NOTHING", regionID); err != nil {
				return fmt.Errorf("import osm_route_regions: %w", err)
			}
		}
	}
	slog.Info("osm import: staging import complete", "region", regionID)
	return nil
}
