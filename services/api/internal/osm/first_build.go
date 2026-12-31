package osm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

var errUseMerge = errors.New("use region merge")

// Autovacuum yields to a conflicting lock only after deadlock_timeout
// (normally one second). Allow several workers to yield in turn, before
// touching the job or public tables. One LOCK statement covers the set.
const privateLockBudget = 30 * time.Second

var privateTimeouts = fmt.Sprintf("SET LOCAL lock_timeout='10s'; SET LOCAL statement_timeout='%dms';", privateLockBudget.Milliseconds())

func (b *importBuild) lockInput(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, privateTimeouts); err != nil {
		return err
	}
	deadline := time.Now().Add(privateLockBudget)
	err := lockStaging(ctx, tx, b.staging)
	if budgetExpired(err, deadline) {
		return fmt.Errorf("%w: staging lock budget exhausted", errUseMerge)
	}
	return err
}

type importBuild struct {
	checkSchema             func(context.Context, pgx.Tx) error
	schema, staging, region string
	tables                  []buildTable
	catalog                 importCatalog
	tuning                  buildTuning
	swapWait                time.Duration
	retryDiscard            bool
}

type buildTuning struct{ sessions, workMB, maintenanceMB, gather, maintenanceWorkers int }

func tuneBuild(shared int64) buildTuning {
	switch {
	case shared >= 4*gib:
		return buildTuning{3, 96, 384, 4, 2}
	case shared >= 2*gib:
		return buildTuning{2, 64, 256, 2, 1}
	default:
		return buildTuning{1, 32, 128, 1, 1}
	}
}

// Use a server timeout for the whole emptiness query: an empty heap left
// behind by deletes can take minutes to scan. A server cancellation leaves
// the transaction available for an explicit rollback.
func checkEmpty(ctx context.Context, tx pgx.Tx) error {
	const budget = 350 * time.Millisecond
	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL statement_timeout='%dms'", budget.Milliseconds())); err != nil {
		return err
	}
	var probes []string
	for _, name := range importNames("public") {
		probes = append(probes, "EXISTS (SELECT FROM "+name+")")
	}
	deadline := time.Now().Add(budget)
	var nonempty bool
	if err := tx.QueryRow(ctx, "SELECT "+strings.Join(probes, " OR ")).Scan(&nonempty); err != nil {
		// Only this query reads the existing public heaps. Let the merge
		// diagnose and repair a corrupt relation by its usual rules.
		if isCorruptionError(err) {
			// The region merge may not read the damaged page again.
			schema, table, _ := extractCorruptedRelation(err)
			slog.Error("osm import: corruption detected while probing public tables", "schema", schema, "table", table, "error", err)
			return fmt.Errorf("%w: probe public tables: %w", errUseMerge, err)
		}
		if budgetExpired(err, deadline) {
			return fmt.Errorf("%w: emptiness check timed out", errUseMerge)
		}
		return err
	}
	if nonempty {
		return fmt.Errorf("%w: public map tables contain data", errUseMerge)
	}
	_, err := tx.Exec(ctx, "SET LOCAL statement_timeout='2s'")
	return err
}

func (b *importBuild) prepare(ctx context.Context, tx pgx.Tx) error {
	if err := dbaccount.PrepareMapImport(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout='500ms'; SET LOCAL statement_timeout='2s'; SET LOCAL row_security=off"); err != nil {
		return err
	}
	if err := b.checkSchema(ctx, tx); err != nil {
		return schemaMismatch(err)
	}
	if err := dbaccount.InSystem(ctx, tx, dbaccount.Maps, func(ctx context.Context) error { return checkEmpty(ctx, tx) }); err != nil {
		return err
	}
	var ways bool
	var shared int64
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM "+b.staging+".osm_ways WHERE "+nonFerry+"), pg_size_bytes(current_setting('shared_buffers'))").Scan(&ways, &shared); err != nil {
		return err
	}
	if !ways {
		return fmt.Errorf("%w: no staged non-ferry way", errUseMerge)
	}
	b.tuning = tuneBuild(shared)
	catalog, err := readImportCatalog(ctx, tx, "public")
	if err != nil {
		return err
	}
	b.catalog = catalog
	b.schema = stagingSchemaPrefix + "build_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	for _, t := range osmtables.All() {
		table, err := readBuildTable(ctx, tx, t, b.staging, b.schema)
		if err != nil {
			return fmt.Errorf("read %s: %w", t.Name, err)
		}
		if err := b.planLoad(ctx, tx, &table); err != nil {
			return fmt.Errorf("plan %s: %w", t.Name, err)
		}
		b.tables = append(b.tables, table)
	}
	_, err = tx.Exec(ctx, "CREATE SCHEMA "+b.schema+"; REVOKE ALL ON SCHEMA "+b.schema+" FROM PUBLIC")
	if err != nil {
		return err
	}
	var sharedSchema bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_namespace n, aclexplode(n.nspacl) g
        WHERE n.nspname=$1 AND g.grantee<>n.nspowner)`, b.schema).Scan(&sharedSchema); err != nil {
		return err
	}
	if sharedSchema {
		return fmt.Errorf("%w: build schema grants access to other roles", errUseMerge)
	}
	return nil
}

// CTAS can use parallel workers. Reconstruct the public column order and
// types explicitly: the staging schema has different IDs and no enrichment
// columns, and old installations need not have the same columns as new ones.
func (b *importBuild) planLoad(ctx context.Context, tx pgx.Tx, t *buildTable) error {
	cols := strings.Join(t.common, ",")
	input := slices.Clone(t.common)
	var from string
	var args []any
	switch t.Name {
	case "osm_ways":
		if !routeDefaultsMatch(t.columns) {
			return fmt.Errorf("%w: route defaults differ", errUseMerge)
		}
		var derived []string
		from, derived = wayRows(b.staging, cols, true)
		input = append(input, derived...)
	case "osm_route_regions", "osm_way_regions":
		table := "osm_ways"
		if t.Name == "osm_route_regions" {
			table = "osm_routes"
		}
		from = regionRows(b.staging, table)
		input = []string{"osm_id", "region_id"}
		args = []any{b.region}
	default:
		if t.Region != osmtables.SourceRegion {
			return fmt.Errorf("%w: unsupported region mapping", errUseMerge)
		}
		from = sourceRows(b.staging, t.Name, t.common, t.ValidateArea)
		input = append(input, "source_region")
		args = []any{b.region}
	}
	var raw, exprs []string
	for _, col := range t.columns {
		value, err := t.columnValue(col, input)
		if err != nil {
			return err
		}
		raw = append(raw, value)
		exprs = append(exprs, "("+value+")::"+col.typ+" AS "+col.name)
	}
	// An explicit cast can succeed where INSERT would reject the same
	// value. Ask the server to type-check the uncast projection under
	// assignment rules. The unnamed statement is never executed.
	source := " FROM (" + from + ") r"
	if _, err := tx.Prepare(ctx, "", "INSERT INTO public."+t.Name+" SELECT "+strings.Join(raw, ",")+source); err != nil {
		return err
	}
	t.load = "CREATE TABLE " + b.schema + "." + t.Name + " AS SELECT " + strings.Join(exprs, ",") + source
	t.args = args
	return nil
}

// Do not evaluate defaults while loading. In particular nextval would
// leave an observable change even if the build was abandoned.
func (t *buildTable) columnValue(col importColumn, input []string) (string, error) {
	if slices.Contains(input, col.name) {
		return "r." + col.name, nil
	}
	switch col.def {
	case "":
		return "NULL", nil
	case "true", "false":
		return col.def, nil
	}
	for _, seq := range t.sequences {
		if seq.col == col.name {
			return fmt.Sprintf("%d + (row_number() OVER () - 1)", seq.first()), nil
		}
	}
	return "", fmt.Errorf("%w: unfamiliar default for %s.%s", errUseMerge, t.Name, col.name)
}

func (t *buildTable) finishSQL(schema string) string {
	name := schema + "." + t.Name
	alter := "ALTER TABLE " + name + " "
	var stmts, changes []string
	for _, c := range t.columns {
		col := "ALTER COLUMN " + c.name
		if c.def != "" {
			changes = append(changes, col+" SET DEFAULT "+c.def)
		}
		if c.compression != "" {
			method := map[string]string{"l": "lz4", "p": "pglz"}[c.compression]
			changes = append(changes, col+" SET COMPRESSION "+method)
		}
		if c.comment != nil {
			stmts = append(stmts, "COMMENT ON COLUMN "+name+"."+c.name+" IS "+quoteLiteral(*c.comment))
		}
	}
	for _, k := range t.constraints {
		changes = append(changes, "ADD CONSTRAINT "+k.name+" "+k.def)
	}
	if len(changes) > 0 {
		stmts = append(stmts, alter+strings.Join(changes, ","))
	}
	for _, def := range t.indexes {
		stmts = append(stmts, strings.Replace(def, " ON public."+t.Name+" ", " ON "+name+" ", 1))
	}
	for _, ix := range t.missing {
		stmts = append(stmts, ix.CreateSQL(schema, false))
	}
	if len(t.reloptions) > 0 {
		stmts = append(stmts, alter+"SET ("+strings.Join(t.reloptions, ",")+")")
	}
	if t.comment != nil {
		stmts = append(stmts, "COMMENT ON TABLE "+name+" IS "+quoteLiteral(*t.comment))
	}
	stmts = append(stmts, alter+"OWNER TO "+t.owner)
	stmts = append(stmts, t.grants...)
	stmts = append(stmts, "ANALYZE "+name)
	return strings.Join(stmts, ";")
}

func (b *importBuild) buildTable(ctx context.Context, conn *pgxpool.Conn, t *buildTable) error {
	return importTransaction(ctx, conn, func(tx pgx.Tx) error {
		p := b.tuning
		if err := dbaccount.PrepareMapImport(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			SET LOCAL statement_timeout=0;
			SET LOCAL lock_timeout='2s';
			SET LOCAL row_security=off;
			SET LOCAL work_mem='%dMB';
			SET LOCAL maintenance_work_mem='%dMB';
			SET LOCAL max_parallel_workers_per_gather=%d;
			SET LOCAL max_parallel_maintenance_workers=%d`, p.workMB, p.maintenanceMB, p.gather, p.maintenanceWorkers)); err != nil {
			return err
		}
		// CTAS writes the initial values before SET COMPRESSION can run.
		if slices.ContainsFunc(t.columns, func(c importColumn) bool { return c.name == "geom" && c.compression == "l" }) {
			if _, err := tx.Exec(ctx, "SET LOCAL default_toast_compression='lz4'"); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, t.load, t.args...)
		if err != nil {
			return err
		}
		t.rows = tag.RowsAffected()
		if t.Name == "osm_ways" {
			// A road and a ferry can refer to the same way. Only winners
			// of the deduplication contribute to the enrichment extent.
			var eligible bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM "+b.schema+".osm_ways WHERE "+nonFerry+")").Scan(&eligible); err != nil {
				return err
			}
			if !eligible {
				return fmt.Errorf("%w: no non-ferry way after deduplication", errUseMerge)
			}
		}
		_, err = tx.Exec(ctx, t.finishSQL(b.schema))
		return err
	})
}

// Acquire before distributing work. A one-connection pool must be able to
// finish every table. Join all workers before cleanup or publication.
func (b *importBuild) build(ctx context.Context, pool *pgxpool.Pool, progress PhaseReporter) error {
	var conns []*pgxpool.Conn
	for range b.tuning.sessions {
		conn, err := builderConnection(ctx, pool)
		if err != nil {
			return err
		}
		if conn == nil {
			break
		}
		defer conn.Release()
		conns = append(conns, conn)
	}
	if len(conns) == 0 {
		return fmt.Errorf("%w: no builder connection available", errUseMerge)
	}
	return b.populate(ctx, pool, progress, conns)
}

func (b *importBuild) populate(ctx context.Context, pool *pgxpool.Pool, progress PhaseReporter, conns []*pgxpool.Conn) error {
	work := make(chan *buildTable, len(b.tables))
	for i := range b.tables {
		work <- &b.tables[i]
	}
	close(work)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var failure error
	finished := make(chan struct{}, len(b.tables))
	report := func(table string, err error) {
		if err == nil {
			finished <- struct{}{}
			return
		}
		mu.Lock()
		defer mu.Unlock()
		// A fatal outcome in any session rules out fallback, even if a
		// different session has already reported a recoverable SQL error.
		if failure == nil || !canMerge(ctx, err) {
			failure = fmt.Errorf("build %s: %w", table, err)
		}
	}
	var sessions atomic.Int64
	sessions.Store(int64(len(conns)))
	for _, conn := range conns {
		wg.Go(func() {
			defer func() {
				if sessions.Add(-1) == 0 {
					close(finished)
				}
			}()
			for table := range work {
				mu.Lock()
				stop := failure != nil
				mu.Unlock()
				if stop {
					return
				}
				report(table.Name, b.buildTable(ctx, conn, table))
			}
		})
	}
	reportTables(finished, pool, progress)
	wg.Wait()
	return failure
}

// reportTables counts the finished tables until the last session closes the
// channel. It runs outside the sessions, so a slow reporter holds up none.
func reportTables(finished <-chan struct{}, pool *pgxpool.Pool, progress PhaseReporter) {
	var done int64
	for range finished {
		done++
		if len(finished) > 0 {
			continue // the next count replaces this one
		}
		// The reporter may itself need a connection of this pool.
		if stats := pool.Stat(); stats.AcquiredConns() < stats.MaxConns() {
			progress.SetProgress(done)
		}
	}
}

func builderConnection(ctx context.Context, pool *pgxpool.Pool) (*pgxpool.Conn, error) {
	wait, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	conn, err := pool.Acquire(wait)
	if ctx.Err() != nil {
		if conn != nil {
			conn.Release()
		}
		return nil, ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) || isConnectionLimit(err) {
		return nil, nil
	}
	return conn, err
}
