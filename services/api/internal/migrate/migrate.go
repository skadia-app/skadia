package migrate

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/database/queryrights"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

//go:embed migrations/*.up.sql
var migrationFS embed.FS

const provisionalMigrationFloor int64 = 900000

var finalizedMigrationAliases = map[int64]int64{}

type schemaVersionQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// migrationDB is what the runner needs from a database handle. Run passes the
// connection that holds the migration lock; a pool satisfies it as well.
type migrationDB interface {
	schemaVersionQuerier
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
}

type SchemaVersionStatus struct {
	Version int64
	Dirty   bool
}

func ensureSchemaMigrations(ctx context.Context, db migrationDB) error {
	_, err := db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version BIGINT PRIMARY KEY NOT NULL,
			dirty   BOOLEAN NOT NULL DEFAULT false
		)`)
	if err != nil {
		return fmt.Errorf("ensure schema_migrations table: %w", err)
	}
	return nil
}

func repairFinalizedMigrationAliases(ctx context.Context, db migrationDB) error {
	for provisional, final := range finalizedMigrationAliases {
		if _, err := db.Exec(ctx, `
			UPDATE schema_migrations
			   SET version = $2
			 WHERE version = $1
			   AND dirty = false
			   AND NOT EXISTS (
				   SELECT 1 FROM schema_migrations WHERE version = $2
			   )`, provisional, final); err != nil {
			return fmt.Errorf("repair finalized migration alias %d -> %d: %w", provisional, final, err)
		}
		if _, err := db.Exec(ctx, `
			DELETE FROM schema_migrations
			 WHERE version = $1
			   AND dirty = false
			   AND EXISTS (
				   SELECT 1 FROM schema_migrations WHERE version = $2
			   )`, provisional, final); err != nil {
			return fmt.Errorf("remove finalized migration alias %d after %d exists: %w", provisional, final, err)
		}
	}
	return nil
}

func normalizeFinalizedMigrationAlias(version int64) int64 {
	if final, ok := finalizedMigrationAliases[version]; ok {
		return final
	}
	return version
}

// CurrentVersion returns the effective schema version for a live database,
// repairing known finalized provisional migration numbers first.
func CurrentVersion(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	return currentVersion(ctx, pool)
}

func currentVersion(ctx context.Context, db migrationDB) (int64, error) {
	if err := ensureSchemaMigrations(ctx, db); err != nil {
		return 0, err
	}
	if err := repairFinalizedMigrationAliases(ctx, db); err != nil {
		return 0, err
	}
	return ReadSchemaVersion(ctx, db)
}

// ReadSchemaVersion returns the effective schema version visible to q. It does
// not mutate state, so it is safe inside read-only transactions.
func ReadSchemaVersion(ctx context.Context, q schemaVersionQuerier) (int64, error) {
	status, err := ReadSchemaVersionStatus(ctx, q)
	if err != nil {
		return 0, err
	}
	if status.Dirty {
		return 0, fmt.Errorf("migration version %d is dirty; manual intervention required", status.Version)
	}
	return status.Version, nil
}

func ReadSchemaVersionStatus(ctx context.Context, q schemaVersionQuerier) (SchemaVersionStatus, error) {
	var current int64
	if err := q.QueryRow(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&current); err != nil {
		return SchemaVersionStatus{}, fmt.Errorf("read current migration version: %w", err)
	}

	var dirty bool
	if err := q.QueryRow(ctx, `SELECT dirty FROM schema_migrations WHERE version = $1`, current).Scan(&dirty); err != nil {
		if current != 0 {
			return SchemaVersionStatus{}, fmt.Errorf("check dirty state for version %d: %w", current, err)
		}
	}
	if dirty {
		return SchemaVersionStatus{Version: current, Dirty: true}, nil
	}

	current = normalizeFinalizedMigrationAlias(current)
	if current >= provisionalMigrationFloor {
		return SchemaVersionStatus{}, fmt.Errorf("schema_migrations contains unfinalized provisional version %d; finalize or repair migration numbering before continuing", current)
	}
	return SchemaVersionStatus{Version: current, Dirty: dirty}, nil
}

type embeddedMigration struct {
	version int64
	name    string
}

// embeddedMigrations lists the embedded *.up.sql files sorted by version.
func embeddedMigrations() ([]embeddedMigration, error) {
	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}
	var all []embeddedMigration
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		// Parse version from filename like "000018_autotag_system.up.sql"
		parts := strings.SplitN(name, "_", 2)
		if len(parts) < 2 {
			continue
		}
		v, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil {
			continue
		}
		all = append(all, embeddedMigration{version: v, name: name})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].version < all[j].version })
	return all, nil
}

// LatestEmbeddedVersion returns the highest migration version embedded in
// this binary, or 0 when there is none.
func LatestEmbeddedVersion() (int64, error) {
	all, err := embeddedMigrations()
	if err != nil || len(all) == 0 {
		return 0, err
	}
	return all[len(all)-1].version, nil
}

// RequireCurrentSchema returns an error unless the schema visible to q is
// exactly at the latest embedded migration version. It only reads, so
// maintenance commands can verify the schema without migrating it.
func RequireCurrentSchema(ctx context.Context, q schemaVersionQuerier) error {
	current, err := ReadSchemaVersion(ctx, q)
	if err != nil {
		return err
	}
	latest, err := LatestEmbeddedVersion()
	if err != nil {
		return err
	}
	switch {
	case current < latest:
		return fmt.Errorf("database schema is at version %d but this binary expects %d: apply the pending migrations first (start the API with this binary)", current, latest)
	case current > latest:
		return fmt.Errorf("database schema is at version %d, newer than this binary (%d): use a matching binary", current, latest)
	}
	return nil
}

// runLockWait paces the wait for the migration lock. A process that gives up
// at the limit exits with an error; its supervisor starts it again and it
// waits anew.
var runLockWait = dbutil.SessionLockWait{Poll: time.Second, LogEvery: 30 * time.Second, Limit: 30 * time.Minute}

// Run reads the current schema version from schema_migrations and applies
// all embedded *.up.sql files with a higher version number, each inside
// its own transaction. It creates the schema_migrations table if missing.
//
// Processes that start together, such as the replicas of one deployment, run
// one after the other. Otherwise two of them could apply the same migration,
// or one could mark a migration dirty that the other has already finished.
// A process of an earlier version does not take the lock.
func Run(ctx context.Context, pool *pgxpool.Pool) error {
	return run(ctx, pool, runLockWait, false)
}

// RunWithServerLogins is Run for an installation whose servers use logins of
// their own. It also creates these logins and hands them the map tables.
func RunWithServerLogins(ctx context.Context, pool *pgxpool.Pool) error {
	return run(ctx, pool, runLockWait, true)
}

// run holds the migration lock while it reads the version and applies the
// migrations, all on the connection that holds the lock: if that session is
// lost, the lock is free for the next process and this one cannot write any
// more.
func run(ctx context.Context, pool *pgxpool.Pool, wait dbutil.SessionLockWait, serverLogins bool) error {
	lock, err := dbutil.WaitSessionLock(ctx, pool, dbutil.SchemaMigrationsLockKey, "schema migrations", wait)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	return applyPendingMigrations(ctx, lock.Conn(), serverLogins)
}

func applyPendingMigrations(ctx context.Context, db migrationDB, serverLogins bool) error {
	current, err := currentVersion(ctx, db)
	if err != nil {
		return err
	}

	all, err := embeddedMigrations()
	if err != nil {
		return err
	}
	var pending []embeddedMigration
	for _, m := range all {
		if m.version > current {
			pending = append(pending, m)
		}
	}

	// L49: Warn about gaps in migration numbering (may indicate missing files).
	if len(pending) > 0 {
		expected := current + 1
		for _, m := range pending {
			if m.version != expected {
				slog.Warn("migration number gap detected", "expected", expected, "found", m.version)
			}
			expected = m.version + 1
		}
	}

	if len(pending) == 0 {
		slog.Info("migrations up to date", "version", current)
		if len(all) == 0 || current > all[len(all)-1].version {
			return nil
		}
		return finishInstallation(ctx, db, serverLogins)
	}

	slog.Info("pending migrations", "current", current, "pending", len(pending))

	for _, m := range pending {
		if err := applyPendingMigration(ctx, db, m); err != nil {
			return err
		}
	}

	slog.Info("all migrations applied", "version", pending[len(pending)-1].version)
	return finishInstallation(ctx, db, serverLogins)
}

// finishInstallation hands the map tables over before it applies the rules:
// a new owner changes the recorded state of a table.
func finishInstallation(ctx context.Context, db migrationDB, serverLogins bool) error {
	if serverLogins {
		if err := installServerLogins(ctx, db); err != nil {
			return err
		}
	}
	return registerTables(ctx, db)
}

// Load the application's visibility predicates only after all tables have
// their final shape and while the installer still holds the migration lock.
func registerTables(ctx context.Context, db migrationDB) error {
	shared, err := accesssql.SharedAccountRules()
	if err != nil {
		return fmt.Errorf("encode shared table predicates: %w", err)
	}
	if err := registerTablesWithRules(ctx, db, shared); err != nil {
		return err
	}
	limitFreeQueries(ctx, db)
	// The limit can take a function of the register from the group. The start
	// check compares the rights with the recorded ones.
	if _, err := db.Exec(ctx, "SELECT skadia_rules.extras()"); err != nil {
		return fmt.Errorf("record the rights of registered functions: %w", err)
	}
	return nil
}

// limitFreeQueries does not stop the start. Free queries check the rights again
// before each run and stay off while they do not fit.
func limitFreeQueries(ctx context.Context, db migrationDB) {
	switch err := queryrights.Limit(ctx, db); {
	case errors.Is(err, queryrights.ErrOpen):
		slog.Warn("Free database queries of the assistant stay off. The database login of the program has to be a superuser, so that it can limit the functions these queries may call.", "error", err)
	case err != nil:
		slog.Warn("The functions of the assistant's free database queries could not be limited. The queries stay off unless the rights already fit. The next start tries again.", "error", err)
	}
}

func registerTablesWithRules(ctx context.Context, db migrationDB, shared []byte) error {
	var issues, partitions []string
	if err := db.QueryRow(ctx, `SELECT skadia_rules.register_tables($1::jsonb),
        ARRAY(SELECT DISTINCT rel FROM skadia_rules.partition_grants)`, shared).Scan(&issues, &partitions); err != nil {
		return fmt.Errorf("register account tables: %w", err)
	}
	if len(issues) != 0 {
		slog.Warn("Some database objects were skipped while applying access rules. Check local schema changes.", "details", issues)
	}
	if len(partitions) != 0 {
		slog.Warn("Removing direct access to time series partitions", "tables", partitions)
	}
	if _, err := db.Exec(ctx, "CALL skadia_rules.apply_rules()"); err != nil {
		return fmt.Errorf("apply account rules (release dependent views before schema changes and restore the rules afterwards): %w", err)
	}
	return nil
}

func applyPendingMigration(ctx context.Context, db migrationDB, m embeddedMigration) error {
	sql, err := migrationFS.ReadFile(path.Join("migrations", m.name))
	if err != nil {
		return fmt.Errorf("read migration %s: %w", m.name, err)
	}

	statement, err := bootstrapRoleSQL(m.name, string(sql))
	if err != nil {
		return err
	}
	return applyMigration(ctx, db, m, statement)
}

// applyMigration runs statement as migration m and records it. Every database
// error of a migration passes through here.
func applyMigration(ctx context.Context, db migrationDB, m embeddedMigration, statement string) error {
	return withMigrationAdvice(runMigration(ctx, db, m, statement))
}

// raiseRoutine is the server routine that reports an error raised with the
// PL/pgSQL statement RAISE. Errors of the server itself name other routines.
const raiseRoutine = "exec_stmt_raise"

// withMigrationAdvice appends the hint and the detail of an error that a
// migration raised itself to err. The text of a database error holds only its
// message and code, and the caller logs nothing else, so the advice of a
// migration that refuses would not reach the operator.
//
// Hints and details that the server adds to its own errors stay out: a detail
// can hold stored values, and a hint advises the author of the statement. A
// raised constraint violation keeps its detail out as well, because such a
// detail names the offending row.
func withMigrationAdvice(err error) error {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr.Routine != raiseRoutine {
		return err
	}
	var advice strings.Builder
	if pgErr.Detail != "" && !strings.HasPrefix(pgErr.Code, "23") {
		advice.WriteString("; detail: " + pgErr.Detail)
	}
	if pgErr.Hint != "" {
		advice.WriteString("; hint: " + pgErr.Hint)
	}
	if advice.Len() == 0 {
		return err
	}
	return fmt.Errorf("%w%s", err, advice.String())
}

func runMigration(ctx context.Context, db migrationDB, m embeddedMigration, statement string) error {
	_, topic, _ := strings.Cut(m.name, "_")
	if topic == "activity_detail_stream.up.sql" || topic == "enrichment_status_errors.up.sql" ||
		topic == "activity_title_settings.up.sql" || topic == "activity_measurement_reads.up.sql" ||
		topic == "activity_zone_profile.up.sql" || topic == "best_effort_request_rules.up.sql" ||
		topic == "activity_lift_reads.up.sql" || topic == "workout_request_reads.up.sql" ||
		topic == "notification_request_reads.up.sql" ||
		topic == "stored_analytics_request_reads.up.sql" || topic == "request_account_scope.up.sql" ||
		topic == "request_account_profile.up.sql" || topic == "route_request_reads.up.sql" ||
		topic == "push_device_request_rules.up.sql" || topic == "share_view_grants.up.sql" ||
		topic == "workshop_receipt_times_reader.up.sql" || topic == "health_request_reads.up.sql" ||
		topic == "time_series_read_grants.up.sql" || topic == "osm_route_ownership.up.sql" ||
		topic == "segment_eligibility_on_read.up.sql" || topic == "empty_heatmap_points.up.sql" ||
		topic == "own_map_full_tracks.up.sql" || topic == "heatmap_outings.up.sql" {
		var applied bool
		if err := retryAfterDeadlock(ctx, deadlockAttempts, deadlockRetryDelay, func() (err error) {
			if applied, err = applyMigrationAtomically(ctx, db, m.version, statement); err != nil {
				return fmt.Errorf("apply migration %d (%s): %w", m.version, m.name, err)
			}
			return nil
		}); err != nil {
			return lockWaitAdvice(err)
		}
		if applied {
			slog.Info("migration applied", "version", m.version, "file", m.name)
		}
		return nil
	}

	// Mark version as dirty before executing
	if _, err := db.Exec(ctx,
		`INSERT INTO schema_migrations (version, dirty) VALUES ($1, true)
		 ON CONFLICT (version) DO UPDATE SET dirty = true`, m.version); err != nil {
		return fmt.Errorf("mark migration %d dirty: %w", m.version, err)
	}

	if err := executeMigration(ctx, db, m, statement); err != nil {
		return err
	}

	// Mark clean and remove old version row. This runs on the session of the
	// migration: when that session is lost after the commit above, the
	// version stays dirty although the migration is applied. Without the
	// lock this process must not write, and the next start refuses until
	// the state has been checked by hand.
	if _, err := db.Exec(ctx, `DELETE FROM schema_migrations WHERE version < $1`, m.version); err != nil {
		return fmt.Errorf("clean old versions after %d: %w", m.version, err)
	}
	if _, err := db.Exec(ctx,
		`UPDATE schema_migrations SET dirty = false WHERE version = $1`, m.version); err != nil {
		return fmt.Errorf("mark migration %d clean: %w", m.version, err)
	}

	slog.Info("migration applied", "version", m.version, "file", m.name)
	return nil
}

// executeMigration runs statement in one transaction.
func executeMigration(ctx context.Context, db migrationDB, m embeddedMigration, statement string) error {
	return retryAfterDeadlock(ctx, deadlockAttempts, deadlockRetryDelay, func() error {
		tx, err := db.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			return fmt.Errorf("begin tx for migration %d: %w", m.version, err)
		}
		if _, err := tx.Exec(ctx, statement); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("execute migration %d (%s): %w", m.version, m.name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit migration %d: %w", m.version, err)
		}
		return nil
	})
}

const (
	// deadlockAttempts is how often one migration transaction runs at most.
	deadlockAttempts = 5
	// deadlockRetryDelay grows with every one of these attempts.
	deadlockRetryDelay = 200 * time.Millisecond

	// SQLSTATE of a transaction the server aborted to resolve a deadlock.
	deadlockDetected = "40P01"
	// SQLSTATE of a lock wait that ran into lock_timeout.
	lockNotAvailable = "55P03"
)

// lockWaitAdvice says what to do when a migration that records its version in
// its own transaction gave up waiting for a lock on every attempt.
func lockWaitAdvice(err error) error {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != lockNotAvailable {
		return err
	}
	return fmt.Errorf("%w: another session, for example a running backup, a long query or an automatic vacuum, "+
		"holds a table this migration needs; nothing was changed, start again when that session has finished", err)
}

// retryAfterDeadlock runs apply again when the server aborted it to resolve a
// deadlock, or when a migration that limits its lock waits with lock_timeout
// did not get a lock in time. apply must be one transaction that leaves
// nothing behind when it fails, and only one process may apply migrations at
// a time (see Run).
//
// Table maintenance (VACUUM and ANALYZE, also the automatic runs) updates the
// catalog row of a table while it still holds its lock on that table. There it
// waits for a transaction that changed the same row, for example with GRANT.
// When that transaction then needs the table exclusively, for example for
// ALTER TABLE or a policy change, the two wait for each other and the server
// aborts one of them. A migration can lose that way without any fault of its
// own. The maintenance run can then go on, so a later attempt usually
// succeeds.
//
// A migration that needs many tables exclusively sets a lock_timeout below
// the server's deadlock_timeout. While it waits behind a long query, every
// other access to the table queues behind the migration; giving up lets
// those accesses through, and the migration steps back before a deadlock is
// reported, so that it is usually not another transaction that fails. The
// next attempt starts with a fresh wait. An automatic vacuum of the table
// does not give way within that time: then every attempt fails, and the
// upgrade can be started again.
func retryAfterDeadlock(ctx context.Context, attempts int, delay time.Duration, apply func() error) error {
	for attempt := 1; ; attempt++ {
		err := apply()
		if err == nil || attempt == attempts {
			return err
		}
		pgErr, ok := errors.AsType[*pgconn.PgError](err)
		switch {
		case ok && pgErr.Code == deadlockDetected:
			slog.Warn("migration lost a deadlock, running it again", "attempt", attempt, "error", err)
		case ok && pgErr.Code == lockNotAvailable:
			slog.Warn("migration did not get a lock in time, running it again", "attempt", attempt, "error", err)
		default:
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (not run again: %w)", err, ctx.Err())
		case <-time.After(time.Duration(min(attempt, deadlockAttempts)) * delay):
		}
	}
}

// applyMigrationAtomically keeps the first-statement policy check,
// schema changes and version bookkeeping in one transaction. Refusing an
// incompatible policy must not leave the database marked dirty.
func applyMigrationAtomically(ctx context.Context, db migrationDB, version int64, statement string) (bool, error) {
	applied := false
	err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Serialize this migration with other attempts before rereading its
		// current version. Ordinary version reads can proceed.
		if _, err := tx.Exec(ctx, "LOCK TABLE schema_migrations IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return fmt.Errorf("lock schema_migrations: %w", err)
		}
		current, err := ReadSchemaVersion(ctx, tx)
		if err != nil {
			return err
		}
		if current >= version {
			return nil
		}
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version, dirty) VALUES ($1, false)", version); err != nil {
			return fmt.Errorf("record migration %d: %w", version, err)
		}
		if _, err := tx.Exec(ctx, "DELETE FROM schema_migrations WHERE version < $1", version); err != nil {
			return fmt.Errorf("clean old versions after %d: %w", version, err)
		}
		applied = true
		return nil
	})
	return applied, err
}
