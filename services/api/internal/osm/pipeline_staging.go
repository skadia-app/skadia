package osm

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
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
	ctx = dbaccount.MapStructure(ctx)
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
// With the job of the area worker it commits only while that job still
// owns the region (writeForJob).
func (p *Pipeline) ClearRegionData(ctx context.Context, regionID, job string) error {
	tx, err := p.Pool.BeginTx(ctx, jobTxOptions(job))
	if err != nil {
		return fmt.Errorf("begin clear region transaction: %w", err)
	}
	defer tx.Rollback(context.Background())

	if err := writeForJob(ctx, tx, job, regionID, func() error {
		return replaceRegion(ctx, tx, &regionUpdate{region: regionID})
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit clear region transaction: %w", err)
	}
	return nil
}

// ImportRegionFromStaging replaces one region from its locked staging tables.
func (p *Pipeline) ImportRegionFromStaging(ctx context.Context, stagingSchema, regionID string) error {
	ctx = dbaccount.MapStructure(ctx)
	conn, err := p.Pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire staging import connection: %w", err)
	}
	defer conn.Release()
	_, err = updateRegion(ctx, conn, regionID, stagingSchema, "", nil)
	return err
}

// importWays writes the ways of the file, except the unchanged ones listed in
// the table same, if any. It runs even if no way is left to write.
func importWays(ctx context.Context, q pgx.Tx, stagingSchema, same string) (inserted, overwritten int64, err error) {
	// === osm_ways: dynamic columns, ON CONFLICT to enforce unique osm_id ===
	// Migration 000195 added a UNIQUE constraint on osm_id. Border ways from
	// multi-region imports are resolved by keeping the latest import (DO UPDATE).
	// chosenWays collapses duplicates before ON CONFLICT DO UPDATE (SQLSTATE
	// 21000).
	// The outer ORDER BY geom restores the spatial order that the deduplication
	// destroys: neighbouring ways share heap pages, so bounding-box and
	// nearest-way reads touch fewer of them.
	wayCols, err := commonColumns(ctx, q, stagingSchema, "osm_ways")
	if err != nil {
		return 0, 0, fmt.Errorf("get way columns: %w", err)
	}
	if len(wayCols) == 0 {
		return 0, 0, nil
	}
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

	// Seed new rows from the same file as a first import. Keep flags on
	// conflict until the final refresh considers every remaining source.
	columns, err := readImportColumns(ctx, q, "public.osm_ways")
	if err != nil {
		return 0, 0, fmt.Errorf("read way defaults: %w", err)
	}
	routeCols, err := commonColumns(ctx, q, stagingSchema, "osm_routes")
	if err != nil {
		return 0, 0, fmt.Errorf("get route columns: %w", err)
	}
	enrich := routeDefaultsMatch(columns) && slices.Contains(routeCols, "network")
	rows, derived := wayRows(stagingSchema, colList, same, enrich)
	// The old conflict key is present only for a row that was overwritten.
	err = q.QueryRow(ctx, fmt.Sprintf(`
			WITH written AS (
				INSERT INTO public.osm_ways (%s, %s)
				%s
				ON CONFLICT (osm_id) DO UPDATE SET %s
				RETURNING OLD.osm_id IS NULL AS fresh)
			SELECT count(*) FILTER (WHERE fresh), count(*) FILTER (WHERE NOT fresh) FROM written
		`, colList, strings.Join(derived, ", "), rows, onConflict)).Scan(&inserted, &overwritten)
	if err != nil {
		return 0, 0, fmt.Errorf("import osm_ways: %w", err)
	}
	return inserted, overwritten, nil
}
