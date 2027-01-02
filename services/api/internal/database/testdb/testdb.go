// Package testdb provides the single test entry point for opening the
// per-worktree isolated test database.
package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
)

const (
	loginRoleTimeout  = 30 * time.Second
	loginRoleTTL      = time.Hour
	roleReplayTimeout = 2 * time.Minute
)

// RequireSafeDSN returns TEST_DATABASE_URL after asserting that it points at a
// dedicated test database. It skips when TEST_DATABASE_URL is unset.
func RequireSafeDSN(t testing.TB) string {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; run via ./scripts/test_db.sh run -- go test, or set it manually")
	}
	if err := ValidateDSN(dsn, os.Getenv("DATABASE_URL")); err != nil {
		t.Fatalf("%v", err)
	}
	return dsn
}

// ValidateDSN rejects production, shared, or ambiguous database names.
// DATABASE_URL may equal TEST_DATABASE_URL only when the parsed database name is
// a per-worktree skadia_test_<slug> database, which is how scripts/test_db.sh
// run isolates app code.
func ValidateDSN(testDSN, databaseURL string) error {
	cfg, err := pgx.ParseConfig(testDSN)
	if err != nil {
		return fmt.Errorf("TEST_DATABASE_URL is not a valid Postgres DSN: %w", err)
	}
	if databaseURL != "" && databaseURL != testDSN {
		return fmt.Errorf("DATABASE_URL must be unset or equal TEST_DATABASE_URL during DB-backed tests")
	}
	if cfg.Database == "skadia" {
		return fmt.Errorf("TEST_DATABASE_URL points at production database 'skadia'; use a dedicated skadia_test database")
	}
	if !isTestDatabaseName(cfg.Database) {
		return fmt.Errorf("TEST_DATABASE_URL must point at a skadia_test_<12-hex-slug> database, got %q", cfg.Database)
	}
	return nil
}

func isTestDatabaseName(name string) bool {
	const prefix = "skadia_test_"
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	slug := strings.TrimPrefix(name, prefix)
	if len(slug) != 12 {
		return false
	}
	for _, r := range slug {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// PoolConns is the size of the pools for tests, also of those of strict. It is
// fixed, so that a test does not run out of connections only on machines with
// few cores.
const PoolConns = 16

// releaseWait is how long a test may take after its end to give back the
// connections it took from the shared pool. Background work that holds one may
// compute for a long time, above all under the race detector.
const releaseWait = 5 * time.Minute

var shared struct {
	once sync.Once
	pool *pgxpool.Pool
	err  error
	// watched holds the running tests that already wait for their
	// connections at the end.
	watched sync.Map
}

// Open returns a connected pool to the per-worktree test database or skips the
// test if TEST_DATABASE_URL is unset.
//
// All tests of a package share the pool: a new connection has empty caches,
// and filling them often takes longer than the test. Do not close it, and
// leave nothing behind in a session: set roles and settings with SET LOCAL,
// and release session locks also when the test fails.
//
// Use OpenOwn for a test that needs a session for itself, counts connections,
// commits changes to the columns of existing tables, or hides tables behind
// temporary ones.
//
// The test fails if it still holds a connection of the pool after its end.
// Background work that holds none at that moment is not noticed and runs on
// into the next test, so a test that starts some must wait for it.
func Open(t testing.TB) *pgxpool.Pool {
	t.Helper()
	dsn := RequireSafeDSN(t)
	shared.once.Do(func() {
		cfg, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			shared.err = err
			return
		}
		cfg.MaxConns = PoolConns
		shared.pool, shared.err = pgxpool.NewWithConfig(context.Background(), cfg)
	})
	if shared.err != nil {
		t.Fatalf("testdb.Open: %v", shared.err)
	}
	pool := shared.pool
	watchReleased(t, pool, releaseWait)
	return pool
}

// watchReleased fails t if it keeps connections of pool for longer than wait
// after its end.
func watchReleased(t testing.TB, pool *pgxpool.Pool, wait time.Duration) {
	// Only the first call of a test waits. Its cleanup runs last, after those
	// that stop what the test started in between.
	if _, again := shared.watched.LoadOrStore(t, struct{}{}); again {
		return
	}
	// A surrounding test may hold connections of its own.
	before := pool.Stat().AcquiredConns()
	t.Cleanup(func() {
		shared.watched.Delete(t)
		if held := waitReleased(pool, before, wait); held > 0 {
			t.Errorf("testdb.Open: %d connections of the shared pool are still in use after the test", held)
		}
	})
}

// waitReleased waits until no more than before connections of pool are in use
// and returns how many are above that after the given time.
func waitReleased(pool *pgxpool.Pool, before int32, wait time.Duration) int32 {
	deadline := time.Now().Add(wait)
	for {
		held := pool.Stat().AcquiredConns() - before
		if held <= 0 || time.Now().After(deadline) {
			return max(held, 0)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// OpenOwn is Open with a pool that belongs to the test alone. It is closed
// when the test ends.
func OpenOwn(t testing.TB) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), RequireSafeDSN(t))
	if err != nil {
		t.Fatalf("testdb.OpenOwn: pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// ReadonlyDSN provisions an ephemeral login role in the test cluster. It
// inherits CONNECT and switches to the database's readonly role on login.
// Tests can run concurrently without changing the configured password.
//
// Cleanup ordering: t.Cleanup runs LIFO. Callers opening a pool or database.DB
// against the returned DSN must register their Close cleanup AFTER calling
// ReadonlyDSN(t) so client connections close before the ephemeral role is
// dropped.
func ReadonlyDSN(t testing.TB) string {
	t.Helper()
	dsn := RequireSafeDSN(t)

	ctx, cancel := context.WithTimeout(context.Background(), loginRoleTimeout)
	defer cancel()

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("testdb.ReadonlyDSN: connect admin: %v", err)
	}
	defer conn.Close(ctx)

	readonly := dbrole.ForDatabase(dbrole.Readonly, conn.Config().Database)
	var canLogin bool
	var roleConfig []string
	if err := conn.QueryRow(ctx,
		`SELECT rolcanlogin, COALESCE(rolconfig, ARRAY[]::text[]) FROM pg_roles WHERE rolname = $1`, readonly,
	).Scan(&canLogin, &roleConfig); err != nil {
		t.Fatalf("testdb.ReadonlyDSN: inspect skadia_readonly: %v", err)
	}
	if !canLogin {
		t.Fatal("testdb.ReadonlyDSN: role skadia_readonly does not have LOGIN attribute")
	}

	roDSN, role := createLogin(t, conn, dsn, "NOSUPERUSER NOCREATEDB NOCREATEROLE INHERIT CONNECTION LIMIT 16 IN ROLE "+pgx.Identifier{readonly}.Sanitize())
	roleIdent := pgx.Identifier{role}.Sanitize()

	alterStmts := make([]string, 0, 1+len(roleConfig))
	alterStmts = append(alterStmts, fmt.Sprintf(`ALTER ROLE %s SET role = %s`, roleIdent, pgQuoteLiteral(readonly)))
	for _, entry := range roleConfig {
		param, value, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(param) == "" {
			t.Fatalf("testdb.ReadonlyDSN: invalid skadia_readonly rolconfig entry %q", entry)
		}
		alterStmts = append(alterStmts, fmt.Sprintf(
			`ALTER ROLE %s SET %s = %s`,
			roleIdent,
			pgx.Identifier{param}.Sanitize(),
			pgQuoteLiteral(value),
		))
	}
	for _, stmt := range alterStmts {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			t.Fatalf("testdb.ReadonlyDSN: %s: %v", stmt, err)
		}
	}

	return roDSN
}

// OpenReadonly returns a connected pool backed by ReadonlyDSN, or skips the
// test if TEST_DATABASE_URL is unset.
func OpenReadonly(t testing.TB) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), ReadonlyDSN(t))
	if err != nil {
		t.Fatalf("testdb.OpenReadonly: pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// SecondOwnerDSN provisions a login that has every right of the owner of the
// test database without being that owner. The cleanup order of ReadonlyDSN
// applies.
func SecondOwnerDSN(t testing.TB) string {
	t.Helper()
	dsn := RequireSafeDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), loginRoleTimeout)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("testdb.SecondOwnerDSN: connect admin: %v", err)
	}
	defer conn.Close(ctx)
	login, _ := createLogin(t, conn, dsn, "SUPERUSER")
	return login
}

// createLogin adds a login with a random name and password on conn and
// returns dsn with it, and its name. The login ends with the test, together
// with its sessions.
func createLogin(t testing.TB, conn *pgx.Conn, dsn, attributes string) (login, role string) {
	t.Helper()
	var suffix [6]byte
	var secret [16]byte
	for _, b := range [][]byte{suffix[:], secret[:]} {
		if _, err := rand.Read(b); err != nil {
			t.Fatalf("testdb: random login: %v", err)
		}
	}
	role = "skadia_test_ro_" + hex.EncodeToString(suffix[:])
	password := hex.EncodeToString(secret[:])
	login, err := dsnWithLogin(dsn, role, password)
	if err != nil {
		t.Fatalf("testdb: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), loginRoleTimeout)
	defer cancel()
	validUntil := time.Now().UTC().Add(loginRoleTTL).Format(time.RFC3339)
	if _, err := conn.Exec(ctx, fmt.Sprintf(`CREATE ROLE %s LOGIN PASSWORD %s VALID UNTIL %s %s`,
		pgx.Identifier{role}.Sanitize(), pgQuoteLiteral(password), pgQuoteLiteral(validUntil), attributes)); err != nil {
		t.Fatalf("testdb: create login %s: %v", role, err)
	}
	t.Cleanup(func() { dropLogin(t, dsn, role) })
	return login, role
}

func dropLogin(t testing.TB, dsn, role string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), loginRoleTimeout)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Errorf("testdb: connect to drop login %s: %v", role, err)
		return
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx,
		`SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE usename = $1 AND pid <> pg_backend_pid()`, role); err != nil {
		t.Errorf("testdb: end the sessions of login %s: %v", role, err)
	}
	if _, err := conn.Exec(ctx, "DROP ROLE IF EXISTS "+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Errorf("testdb: drop login %s: %v", role, err)
	}
}

func dsnWithLogin(dsn, role, password string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("parse dsn url: %w", err)
	}
	if u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return "", fmt.Errorf("TEST_DATABASE_URL must use postgres:// or postgresql:// URI scheme, got %q", u.Scheme)
	}
	q := u.Query()
	q.Del("user")
	q.Del("password")
	u.RawQuery = q.Encode()
	u.User = url.UserPassword(role, password)
	return u.String(), nil
}

func pgQuoteLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// LockForRoleReplay prepares tx for replaying a migration that moves the
// grants of the database roles. Call it before tx changes anything.
//
// The original roles belong to the whole database server, not to one test
// database. Two test runs that replay such a migration at the same time in
// their own databases would deadlock on them. The row lock lets the second
// run wait here, before it holds anything the first one needs. All replays
// lock the same role, on behalf of all original roles, and they lock its row
// because an advisory lock would only count within one database.
//
// The replay changes the grants on the tables and afterwards needs the
// tables exclusively, for their policies. A maintenance run that is just
// finishing one of these tables waits for the replay at that point and still
// holds its own lock on the table; the server would abort the replay to
// resolve that deadlock. With every table in the public schema locked first,
// no maintenance run can be inside one of them.
func LockForRoleReplay(ctx context.Context, t testing.TB, tx pgx.Tx) {
	t.Helper()
	// A replay takes seconds and a maintenance run on a test table not much
	// longer; a longer wait for either means that something is stuck.
	lockCtx, cancel := context.WithTimeout(ctx, roleReplayTimeout)
	defer cancel()
	var role string
	if err := tx.QueryRow(lockCtx, `SELECT rolname FROM pg_authid WHERE rolname = 'skadia_sql_agent' FOR UPDATE`).Scan(&role); err != nil {
		t.Fatalf("testdb.LockForRoleReplay: wait for the replay of another test run: %v", err)
	}
	if _, err := tx.Exec(lockCtx, `
DO $$
DECLARE
    tbl regclass;
BEGIN
    FOR tbl IN SELECT c.oid FROM pg_class c
               WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p')
               ORDER BY c.oid LOOP
        EXECUTE format('LOCK TABLE %s IN ACCESS EXCLUSIVE MODE', tbl);
    END LOOP;
END
$$`); err != nil {
		t.Fatalf("testdb.LockForRoleReplay: lock the tables: %v", err)
	}
}

// UndoRoleDependencies prepares a locked role replay. The historical
// transfer moves table grants only. Both replay suites must unwind the
// later column grants, policies and views that depend on the role helper.
// Each suite first undoes any grants specific to its starting schema.
func UndoRoleDependencies(t testing.TB, tx pgx.Tx, dir string, prerequisites ...string) {
	t.Helper()
	topics := append(prerequisites, "rule_preview_apps", "recording_group_sports", "sql_agent_data_areas",
		"activity_zone_profile", "activity_measurement_reads", "contribution_outings",
		"segments_of_counting_activities", "workshop_receipt_times_reader", "workshop_maintenance_reader")
	if err := undoTopics(t.Context(), tx, dir, topics); err != nil {
		t.Fatal(err)
	}
}

type executor interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// UndoAccountRules removes the dependent routines and directory policies
// before replaying grants from migrations predating account roles.
func UndoAccountRules(ctx context.Context, q executor, dir string) error {
	return undoTopics(ctx, q, dir, []string{"agent_write_areas", "agent_operations", "agent_external_accesses", "ml_login", "server_logins", "account_start_check", "rule_state_by_name", "free_query_function_rights", "assistant_write_limits", "handoff_and_revision_triggers", "segment_eligibility_on_read", "governance_projection", "finish_account_deletion", "account_directory", "account_management", "account_rules"})
}

func undoTopics(ctx context.Context, q executor, dir string, topics []string) error {
	for _, topic := range topics {
		paths, err := filepath.Glob(filepath.Join(dir, "*_"+topic+".down.sql"))
		if err != nil || len(paths) != 1 {
			return fmt.Errorf("find %s downgrade: %v %v", topic, paths, err)
		}
		raw, err := os.ReadFile(paths[0])
		if err != nil {
			return err
		}
		if _, err := q.Exec(ctx, string(raw)); err != nil {
			return fmt.Errorf("roll back %s: %v", topic, err)
		}
	}
	return nil
}

// SetRequestAccount assumes the installation's request role for the current
// transaction. An empty userID clears the account. Rollback (including to a
// savepoint) restores both settings without changing the pool's login.
func SetRequestAccount(t testing.TB, tx pgx.Tx, userID string) {
	t.Helper()
	role := dbrole.ForDatabase(dbrole.Request, tx.Conn().Config().Database)
	if _, err := tx.Exec(t.Context(), "SET LOCAL ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatalf("set request role: %v", err)
	}
	if _, err := tx.Exec(t.Context(), "SET LOCAL app.current_user_id = "+pgQuoteLiteral(userID)); err != nil {
		t.Fatalf("set request account: %v", err)
	}
}

// CleanupUserJobs removes rows that have no foreign key to the test account.
func CleanupUserJobs(t testing.TB, pool *pgxpool.Pool, userID string) {
	t.Helper()
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id=$1`, userID); err != nil {
			t.Errorf("delete test jobs: %v", err)
		}
	})
}

// AssertTrackMasked checks the track that others see, for a recording that is
// either fully inside a zone or entirely outside all zones. The owner's map
// lines show the full track in both cases.
func AssertTrackMasked(t testing.TB, pool *pgxpool.Pool, id string, masked bool) {
	t.Helper()
	var empty, full bool
	if err := pool.QueryRow(t.Context(), `SELECT COALESCE(ST_IsEmpty(track_public),false),
  (SELECT array_agg(geom ORDER BY id) FROM heatmap_lines WHERE activity_id=$1)
  IS NOT DISTINCT FROM (SELECT array_agg(l) FROM skadia_heatmap_track_lines(track_full) l)
  FROM activity_tracks WHERE activity_id=$1`, id).Scan(&empty, &full); err != nil || empty != masked || !full {
		t.Fatalf("want masked %t and the owner's full lines: empty %t, full lines %t, error %v", masked, empty, full, err)
	}
}
