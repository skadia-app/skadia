package osm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

// repairOptions configures repairCorruptedTableWith. Tests use their own
// schema, index list and lock key, and force the DROP + RENAME fallback.
type repairOptions struct {
	schema  string
	indexes []RequiredIndex
	// lockKey is the required-index maintenance lock; the repair holds it
	// so no maintenance build runs on the table while it is replaced.
	lockKey int64
	// lockWait bounds the wait for a running maintenance run. After it the
	// repair goes on without the lock: the import retrying its merge needs
	// the table back.
	lockWait time.Duration
	// lockTimeout and lockAttempts bound the wait for the table lock of the
	// TRUNCATE and of the DROP + RENAME (readers hold weaker locks that
	// conflict with both).
	lockTimeout  time.Duration
	lockAttempts int
	// forceDropRename skips the TRUNCATE path.
	forceDropRename bool
}

func defaultRepairOptions() repairOptions {
	return repairOptions{
		schema:       "public",
		indexes:      requiredIndexes,
		lockKey:      OSMRequiredIndexesLockKey,
		lockWait:     30 * time.Second,
		lockTimeout:  10 * time.Second,
		lockAttempts: 6,
	}
}

// repairCorruptedTable attempts to salvage data from a corrupted table using
// zero_damaged_pages (skips corrupted pages). Returns row counts before/after
// for logging the extent of data loss. Requires superuser privileges.
//
// Strategy: copy the readable rows with zero_damaged_pages into a new table
// built LIKE the original (created and filled in one transaction, so with
// wal_level=minimal the copy writes no WAL) → TRUNCATE original and
// reinsert (one transaction; keeps indexes and constraints) → ANALYZE. If
// the TRUNCATE fails (table structure corrupted), the copy replaces the
// table (DROP + RENAME, see replaceWithRepairCopy), which keeps the data,
// column defaults, NOT NULL and CHECK constraints, identity and owned
// sequences, owner, grants, row security, storage options and comments;
// primary key, unique and exclusion constraints and all indexes are then
// built again.
func repairCorruptedTable(ctx context.Context, pool *pgxpool.Pool, table string) (before, after int, err error) {
	return repairCorruptedTableWith(ctx, pool, table, defaultRepairOptions())
}

func repairCorruptedTableWith(ctx context.Context, pool *pgxpool.Pool, table string, opts repairOptions) (before, after int, err error) {
	schema := opts.schema
	if !validSchemaRe.MatchString(schema) || !validSchemaRe.MatchString(table) {
		return 0, 0, fmt.Errorf("invalid table name: %q.%q", schema, table)
	}
	qualified := schema + "." + table
	repairName := table + "_repair"
	repairTable := schema + "." + repairName

	// The copy and the swap run on the session that holds the maintenance
	// lock, or on a plain connection when a maintenance run kept the lock.
	// The constraints and indexes of a replaced table are built afterwards
	// on other connections, also when that session is lost: the table needs
	// them back.
	lock, err := maintenanceLockForRepair(ctx, pool, opts)
	if err != nil {
		return 0, 0, err
	}
	var conn *pgxpool.Conn
	if lock != nil {
		defer lock.Unlock()
		conn = lock.Conn()
	} else {
		slog.Warn("repair: index maintenance lock still held, repairing without it", "table", qualified, "waited", opts.lockWait)
		conn, err = pool.Acquire(ctx)
		if err != nil {
			return 0, 0, fmt.Errorf("acquire connection: %w", err)
		}
		defer conn.Release()
	}

	// Best-effort row count before repair (might fail on corruption)
	_ = conn.QueryRow(ctx, "SELECT count(*) FROM "+qualified).Scan(&before)

	// Enable zero_damaged_pages to skip corrupted pages during read
	if _, err := conn.Exec(ctx, "SET zero_damaged_pages = on"); err != nil {
		return 0, 0, fmt.Errorf("SET zero_damaged_pages failed (superuser required?): %w", err)
	}
	defer func() {
		if _, err := conn.Exec(context.Background(), "SET zero_damaged_pages = off"); err != nil {
			slog.Warn("repair: resetting zero_damaged_pages failed", "table", qualified, "error", err)
		}
	}()
	// The copy and the index builds run for minutes on large tables.
	if _, err := conn.Exec(ctx, "SET statement_timeout = 0"); err != nil {
		return 0, 0, fmt.Errorf("SET statement_timeout: %w", err)
	}
	defer func() {
		if _, err := conn.Exec(context.Background(), "RESET statement_timeout"); err != nil {
			slog.Warn("repair: resetting statement_timeout failed", "table", qualified, "error", err)
		}
	}()

	cols, err := repairCopyColumns(ctx, conn, schema, table)
	if err != nil {
		return 0, 0, fmt.Errorf("read columns of %s: %w", qualified, err)
	}
	colList := strings.Join(cols, ", ")

	// Copy the readable rows into a table with the original's column
	// definitions (defaults, NOT NULL, CHECK, identity, generated columns,
	// statistics, storage, compression, comments) but no indexes: rows
	// first, indexes only if the copy replaces the table.
	if _, err := conn.Exec(ctx, "DROP TABLE IF EXISTS "+repairTable); err != nil {
		return 0, 0, fmt.Errorf("drop stale repair table: %w", err)
	}
	if err := execInTx(ctx, conn,
		"CREATE TABLE "+repairTable+" (LIKE "+qualified+" INCLUDING ALL EXCLUDING INDEXES)",
		"INSERT INTO "+repairTable+" ("+colList+") OVERRIDING SYSTEM VALUE SELECT "+colList+" FROM "+qualified,
	); err != nil {
		return 0, 0, fmt.Errorf("copy into repair table failed: %w", err)
	}
	// From here on every failure drops the copy again.
	copyKept := false
	defer func() {
		if copyKept {
			return
		}
		dropCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, dropErr := conn.Exec(dropCtx, "DROP TABLE IF EXISTS "+repairTable); dropErr != nil {
			slog.Warn("repair: dropping the repair table failed", "table", repairTable, "error", dropErr)
		}
	}()

	_ = conn.QueryRow(ctx, "SELECT count(*) FROM "+repairTable).Scan(&after)

	replaced := false
	if opts.forceDropRename {
		slog.Warn("repair: TRUNCATE path skipped, replacing the table", "table", qualified)
		replaced = true
	} else {
		truncErr := retryOnLockTimeout(ctx, opts, func() error {
			return execInTx(ctx, conn,
				fmt.Sprintf("SET LOCAL lock_timeout = '%dms'", opts.lockTimeout.Milliseconds()),
				"TRUNCATE "+qualified,
				"INSERT INTO "+qualified+" ("+colList+") OVERRIDING SYSTEM VALUE SELECT "+colList+" FROM "+repairTable,
			)
		})
		switch {
		case truncErr == nil:
		case isLockTimeout(truncErr) || ctx.Err() != nil:
			return before, after, fmt.Errorf("repair of %s: %w", qualified, truncErr)
		default:
			// TRUNCATE or the reinsert failed: replace the table.
			slog.Warn("repair: TRUNCATE failed, falling back to DROP+RENAME", "table", qualified, "error", truncErr)
			replaced = true
		}
	}

	if replaced {
		snap, err := replaceWithRepairCopy(ctx, conn, schema, table, repairName, opts)
		if err != nil {
			return before, after, err
		}
		copyKept = true // the copy is the table now
		if err := restoreReplacedTable(ctx, pool, schema, table, snap, opts); err != nil {
			return before, after, err
		}
	}

	if _, err := conn.Exec(ctx, "ANALYZE "+qualified); err != nil {
		slog.Warn("repair: analyze failed", "table", qualified, "error", err)
	}

	slog.Info("repair: table repaired",
		"table", qualified, "replaced", replaced, "rows_before", before, "rows_after", after,
		"rows_lost", before-after)
	return before, after, nil
}

// execInTx runs stmts in one transaction on conn; on an error it rolls back.
func execInTx(ctx context.Context, conn *pgxpool.Conn, stmts ...string) error {
	if _, err := conn.Exec(ctx, "BEGIN"); err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	for _, stmt := range stmts {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			rollbackCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if _, rbErr := conn.Exec(rollbackCtx, "ROLLBACK"); rbErr != nil {
				slog.Warn("repair: rollback failed", "error", rbErr)
			}
			cancel()
			return err
		}
	}
	if _, err := conn.Exec(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func isLockTimeout(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "55P03"
}

// retryOnLockTimeout runs fn up to opts.lockAttempts times while it fails
// with a lock timeout.
func retryOnLockTimeout(ctx context.Context, opts repairOptions, fn func() error) error {
	var err error
	for attempt := range max(1, opts.lockAttempts) {
		if err = fn(); err == nil || !isLockTimeout(err) {
			return err
		}
		slog.Info("repair: table lock not granted, trying again", "attempt", attempt+1, "error", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return err
}

// repairCopyColumns returns the quoted columns of schema.table that take
// inserted values: all but dropped and generated columns.
func repairCopyColumns(ctx context.Context, conn *pgxpool.Conn, schema, table string) ([]string, error) {
	rows, err := conn.Query(ctx, `
		SELECT quote_ident(a.attname)
		FROM pg_attribute a
		WHERE a.attrelid = to_regclass(quote_ident($1) || '.' || quote_ident($2))
		  AND a.attnum > 0 AND NOT a.attisdropped AND a.attgenerated = ''
		ORDER BY a.attnum`, schema, table)
	if err != nil {
		return nil, err
	}
	cols, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err == nil && len(cols) == 0 {
		err = fmt.Errorf("no columns found")
	}
	return cols, err
}

// tableSnapshot is what replaceWithRepairCopy reads from the original table
// before it drops it.
type tableSnapshot struct {
	owner       string
	rowSecurity bool
	forceRLS    bool
	reloptions  []string
	comment     *string
	grants      []string
	owned       []ownedSequence
	constraints []tableConstraint // primary key, unique, exclusion
	indexes     []string          // CREATE INDEX statements of indexes no constraint owns
}

type ownedSequence struct{ seq, col string }

type tableConstraint struct{ name, def string }

func readTableSnapshot(ctx context.Context, conn *pgxpool.Conn, schema, table string) (tableSnapshot, error) {
	var snap tableSnapshot
	qualified := schema + "." + table
	rel := `to_regclass(quote_ident($1) || '.' || quote_ident($2))`
	if err := conn.QueryRow(ctx, `
		SELECT quote_ident(pg_get_userbyid(c.relowner)), c.relrowsecurity, c.relforcerowsecurity,
		       COALESCE(c.reloptions, '{}'), obj_description(c.oid, 'pg_class')
		FROM pg_class c WHERE c.oid = `+rel, schema, table).Scan(
		&snap.owner, &snap.rowSecurity, &snap.forceRLS, &snap.reloptions, &snap.comment); err != nil {
		return snap, fmt.Errorf("read table properties: %w", err)
	}

	grants, err := tableGrantStmts(ctx, conn, qualified)
	if err != nil {
		slog.Warn("repair: reading table grants failed; restoring the default OSM grants", "table", qualified, "error", err)
		if schema == "public" {
			grants = osmTableGrantStmts(table, conn.Conn().Config().Database)
		} else {
			grants = osmTableGrantStmts(qualified, conn.Conn().Config().Database)
		}
	}
	snap.grants = grants

	rows, err := conn.Query(ctx, `
		SELECT d.objid::regclass::text, quote_ident(a.attname)
		FROM pg_depend d
		JOIN pg_class s ON s.oid = d.objid AND s.relkind = 'S'
		JOIN pg_attribute a ON a.attrelid = d.refobjid AND a.attnum = d.refobjsubid
		WHERE d.classid = 'pg_class'::regclass AND d.refclassid = 'pg_class'::regclass
		  AND d.refobjid = `+rel+` AND d.deptype = 'a'`, schema, table)
	if err != nil {
		return snap, fmt.Errorf("read owned sequences: %w", err)
	}
	if snap.owned, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (ownedSequence, error) {
		var o ownedSequence
		err := row.Scan(&o.seq, &o.col)
		return o, err
	}); err != nil {
		return snap, fmt.Errorf("read owned sequences: %w", err)
	}

	rows, err = conn.Query(ctx, `
		SELECT quote_ident(conname), pg_get_constraintdef(oid)
		FROM pg_constraint
		WHERE conrelid = `+rel+` AND contype IN ('p', 'u', 'x')
		ORDER BY contype, conname`, schema, table)
	if err != nil {
		return snap, fmt.Errorf("read constraints: %w", err)
	}
	if snap.constraints, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (tableConstraint, error) {
		var c tableConstraint
		err := row.Scan(&c.name, &c.def)
		return c, err
	}); err != nil {
		return snap, fmt.Errorf("read constraints: %w", err)
	}

	rows, err = conn.Query(ctx, `
		SELECT pg_get_indexdef(i.indexrelid)
		FROM pg_index i
		WHERE i.indrelid = `+rel+`
		  AND NOT EXISTS (SELECT 1 FROM pg_constraint c WHERE c.conindid = i.indexrelid AND c.conrelid = i.indrelid)
		ORDER BY i.indexrelid`, schema, table)
	if err != nil {
		return snap, fmt.Errorf("read indexes: %w", err)
	}
	if snap.indexes, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return snap, fmt.Errorf("read indexes: %w", err)
	}

	// Properties the replacement does not carry over; none exist on the
	// OSM tables today.
	var policies, triggers int
	var replIdent string
	if err := conn.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM pg_policy WHERE polrelid = `+rel+`),
		       (SELECT count(*) FROM pg_trigger WHERE tgrelid = `+rel+` AND NOT tgisinternal),
		       (SELECT relreplident::text FROM pg_class WHERE oid = `+rel+`)`, schema, table).Scan(&policies, &triggers, &replIdent); err != nil {
		return snap, fmt.Errorf("read policies and triggers: %w", err)
	}
	if policies > 0 || triggers > 0 || replIdent != "d" {
		slog.Warn("repair: the replaced table loses its row security policies, triggers and replica identity; restore them by hand",
			"table", qualified, "policies", policies, "triggers", triggers, "replica_identity", replIdent)
	}
	return snap, nil
}

// replaceWithRepairCopy replaces schema.table with the filled repair copy in
// one transaction, so readers see either the old or the new table:
//
//   - the copy gets the original's owner, row security flags, storage
//     options and table comment;
//   - identity columns of the copy continue after the original's identity
//     sequences and the copied values (INCLUDING IDENTITY gives the copy
//     fresh sequences);
//   - sequences owned by columns of the table (serial columns such as
//     osm_ways.way_id, whose default the copy shares) are released before the
//     DROP, which would drop them with the table, and owned by the same
//     columns of the renamed copy afterwards.
//
// Grants are applied after the commit. A table another object depends on
// (a view) cannot be dropped; the transaction rolls back and the original
// stays.
func replaceWithRepairCopy(ctx context.Context, conn *pgxpool.Conn, schema, table, repairName string, opts repairOptions) (tableSnapshot, error) {
	qualified := schema + "." + table
	repairTable := schema + "." + repairName
	snap, err := readTableSnapshot(ctx, conn, schema, table)
	if err != nil {
		return snap, fmt.Errorf("repair of %s: %w", qualified, err)
	}

	stmts := []string{
		fmt.Sprintf("SET LOCAL lock_timeout = '%dms'", opts.lockTimeout.Milliseconds()),
		"ALTER TABLE " + repairTable + " OWNER TO " + snap.owner,
	}
	// Identity sequences: continue after the larger of the original
	// sequence's last value and the largest copied value; skip when both
	// are unset.
	identity, err := identitySetvalStmts(ctx, conn, schema, table, repairTable)
	if err != nil {
		return snap, fmt.Errorf("repair of %s: %w", qualified, err)
	}
	stmts = append(stmts, identity...)
	for _, o := range snap.owned {
		stmts = append(stmts, "ALTER SEQUENCE "+o.seq+" OWNED BY NONE")
	}
	stmts = append(stmts,
		"DROP TABLE "+qualified,
		"ALTER TABLE "+repairTable+" RENAME TO "+table,
	)
	for _, o := range snap.owned {
		stmts = append(stmts, "ALTER SEQUENCE "+o.seq+" OWNED BY "+qualified+"."+o.col)
	}
	if snap.rowSecurity {
		stmts = append(stmts, "ALTER TABLE "+qualified+" ENABLE ROW LEVEL SECURITY")
	}
	if snap.forceRLS {
		stmts = append(stmts, "ALTER TABLE "+qualified+" FORCE ROW LEVEL SECURITY")
	}
	if len(snap.reloptions) > 0 {
		stmts = append(stmts, "ALTER TABLE "+qualified+" SET ("+strings.Join(snap.reloptions, ", ")+")")
	}
	if snap.comment != nil {
		stmts = append(stmts, "COMMENT ON TABLE "+qualified+" IS "+quoteLiteral(*snap.comment))
	}

	if err := retryOnLockTimeout(ctx, opts, func() error { return execInTx(ctx, conn, stmts...) }); err != nil {
		return snap, fmt.Errorf("replace %s with the repair copy: %w", qualified, err)
	}
	applyGrantStmts(ctx, conn, qualified, snap.grants)
	return snap, nil
}

// identitySetvalStmts returns the setval statements that let the copy's
// identity sequences continue after the original's.
func identitySetvalStmts(ctx context.Context, conn *pgxpool.Conn, schema, table, repairTable string) ([]string, error) {
	qualified := schema + "." + table
	rows, err := conn.Query(ctx, `
		SELECT quote_ident(a.attname), pg_get_serial_sequence($3, a.attname)
		FROM pg_attribute a
		WHERE a.attrelid = to_regclass(quote_ident($1) || '.' || quote_ident($2))
		  AND a.attidentity <> '' AND NOT a.attisdropped`, schema, table, qualified)
	if err != nil {
		return nil, fmt.Errorf("read identity columns: %w", err)
	}
	type identityCol struct {
		col string
		seq *string
	}
	cols, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (identityCol, error) {
		var c identityCol
		err := row.Scan(&c.col, &c.seq)
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("read identity columns: %w", err)
	}
	var stmts []string
	for _, c := range cols {
		last := "NULL::bigint"
		if c.seq != nil {
			last = "pg_sequence_last_value(" + quoteLiteral(*c.seq) + "::regclass)"
		}
		stmts = append(stmts, fmt.Sprintf(
			"SELECT setval(pg_get_serial_sequence(%s, %s), v) FROM (SELECT GREATEST(%s, (SELECT max(%s) FROM %s)::bigint) AS v) s WHERE v IS NOT NULL",
			quoteLiteral(repairTable), quoteLiteral(strings.Trim(c.col, `"`)), last, c.col, repairTable))
	}
	return stmts, nil
}

func quoteLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// restoreReplacedTable builds what the replaced table lost: its primary
// key, unique and exclusion constraints, then every other index it had,
// then any required index still missing (the registry is the fallback when
// the old definitions could not be read or built). Constraints and indexes
// are built after the data, with plain (non-concurrent) builds. Indexes
// that could not be restored are logged; a required unique index that is
// missing afterwards fails the repair, because the merge needs it for its
// ON CONFLICT clauses.
func restoreReplacedTable(ctx context.Context, pool *pgxpool.Pool, schema, table string, snap tableSnapshot, opts repairOptions) error {
	qualified := schema + "." + table

	build, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("repair of %s: no connection to rebuild indexes: %w", qualified, err)
	}
	reset, err := prepareIndexSession(ctx, build)
	if err != nil {
		build.Release()
		return fmt.Errorf("repair of %s: %w", qualified, err)
	}
	for _, c := range snap.constraints {
		if _, err := build.Exec(ctx, "ALTER TABLE "+qualified+" ADD CONSTRAINT "+c.name+" "+c.def); err != nil {
			slog.Warn("repair: constraint not restored", "table", qualified, "constraint", c.name, "definition", c.def, "error", err)
		}
	}
	for _, def := range snap.indexes {
		stmt := strings.Replace(def, " INDEX ", " INDEX IF NOT EXISTS ", 1)
		if _, err := build.Exec(ctx, stmt); err != nil {
			slog.Warn("repair: index not restored", "table", qualified, "definition", def, "error", err)
		}
	}
	reset()
	build.Release()

	res := ensureTableIndexes(ctx, pool, schema, opts.indexes, []string{table}, 1)
	slog.Info("repair: indexes restored", "table", qualified,
		"constraints", len(snap.constraints), "indexes", len(snap.indexes),
		"required_built", res.Actions[IndexCreated]+res.Actions[IndexRebuilt],
		"required_unresolved", len(res.Unresolved))
	var missingUnique []string
	for _, ix := range requiredIndexesFor(opts.indexes, table) {
		if a, bad := res.Unresolved[ix.Name]; bad && ix.Unique {
			missingUnique = append(missingUnique, ix.Name+" ("+string(a)+")")
		}
	}
	if len(missingUnique) > 0 {
		slices.Sort(missingUnique)
		return fmt.Errorf("repair of %s: required unique index not restored: %s", qualified, strings.Join(missingUnique, ", "))
	}
	return nil
}

// maintenanceLockForRepair waits up to opts.lockWait for the maintenance
// lock. It returns nil without an error when another session still holds
// the lock after the wait.
//
// The wait ends at its limit also when no attempt came through, for example
// while the pool had no free connection. One more attempt therefore follows
// it, bounded by ctx only: the repair goes on without the lock only after
// the server said that another session holds it. That session can be one
// the wait gave up at its limit while its attempt was still running.
func maintenanceLockForRepair(ctx context.Context, pool *pgxpool.Pool, opts repairOptions) (*dbutil.SessionLock, error) {
	lock, err := dbutil.WaitSessionLock(ctx, pool, opts.lockKey, indexMaintenanceLockName,
		dbutil.SessionLockWait{Poll: time.Second, LogEvery: 10 * time.Second, Limit: opts.lockWait})
	if errors.Is(err, dbutil.ErrSessionLockTimeout) {
		return dbutil.TrySessionLock(ctx, pool, opts.lockKey, indexMaintenanceLockName)
	}
	return lock, err
}
