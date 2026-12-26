package testdb_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestOpenSkipsWithoutEnv(t *testing.T) {
	if os.Getenv("SKADIA_TESTDB_SKIP_SUBPROCESS") == "1" {
		t.Setenv("TEST_DATABASE_URL", "")
		testdb.Open(t)
		t.Fatal("testdb.Open returned without skipping")
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestOpenSkipsWithoutEnv$", "-test.v")
	cmd.Env = withoutEnv(os.Environ(), "TEST_DATABASE_URL")
	cmd.Env = append(cmd.Env, "SKADIA_TESTDB_SKIP_SUBPROCESS=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("subprocess: %v\n%s", err, out)
	}
	if !bytes.Contains(out, []byte("TEST_DATABASE_URL not set")) {
		t.Fatalf("subprocess did not report TEST_DATABASE_URL skip:\n%s", out)
	}
}

func TestValidateDSNRejectsProductionDB(t *testing.T) {
	err := testdb.ValidateDSN("postgres://skadia:secret@localhost:5432/skadia?sslmode=disable", "")
	if err == nil || !strings.Contains(err.Error(), "production database") {
		t.Fatalf("ValidateDSN should reject production database, got %v", err)
	}
}

func TestValidateDSNRejectsNonTestDB(t *testing.T) {
	err := testdb.ValidateDSN("postgres://skadia:secret@localhost:5432/analytics_tmp?sslmode=disable", "")
	if err == nil || !strings.Contains(err.Error(), "skadia_test") {
		t.Fatalf("ValidateDSN should reject non-test database, got %v", err)
	}
}

func TestValidateDSNRejectsSharedTestDB(t *testing.T) {
	err := testdb.ValidateDSN("postgres://skadia:secret@localhost:5432/skadia_test?sslmode=disable", "")
	if err == nil || !strings.Contains(err.Error(), "skadia_test_<12-hex-slug>") {
		t.Fatalf("ValidateDSN should reject shared skadia_test database, got %v", err)
	}
}

func TestValidateDSNRejectsInvalidSlug(t *testing.T) {
	for _, name := range []string{
		"skadia_test_",
		"skadia_test_shared",
		"skadia_test_abcdef12345",
		"skadia_test_abcdef12345g",
	} {
		t.Run(name, func(t *testing.T) {
			err := testdb.ValidateDSN("postgres://skadia:secret@localhost:5432/"+name+"?sslmode=disable", "")
			if err == nil || !strings.Contains(err.Error(), "skadia_test_<12-hex-slug>") {
				t.Fatalf("ValidateDSN should reject invalid slug %q, got %v", name, err)
			}
		})
	}
}

func TestValidateDSNRejectsConflictingDatabaseURL(t *testing.T) {
	testDSN := "postgres://skadia:secret@localhost:5432/skadia_test_abcdef123456?sslmode=disable"
	databaseURL := "postgres://skadia:secret@localhost:5432/skadia?sslmode=disable"
	err := testdb.ValidateDSN(testDSN, databaseURL)
	if err == nil || !strings.Contains(err.Error(), "DATABASE_URL must be unset or equal TEST_DATABASE_URL") {
		t.Fatalf("ValidateDSN should reject conflicting DATABASE_URL, got %v", err)
	}
}

func TestValidateDSNAllowsEqualEnvWhenDatabaseIsTestDB(t *testing.T) {
	dsn := "postgres://skadia:secret@localhost:5432/skadia_test_abcdef123456?sslmode=disable"
	if err := testdb.ValidateDSN(dsn, dsn); err != nil {
		t.Fatalf("ValidateDSN should allow DATABASE_URL equality for isolated test DB: %v", err)
	}
}

func TestOpenReturnsPoolWhenEnvSet(t *testing.T) {
	pool := testdb.Open(t)
	if err := pool.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
}

func TestOpenReadonlyUsesSkadiaReadonlyRole(t *testing.T) {
	ctx := context.Background()
	adminPool := testdb.Open(t)

	var canLogin bool
	var roleConfig []string
	if err := adminPool.QueryRow(ctx,
		`SELECT rolcanlogin, COALESCE(rolconfig, ARRAY[]::text[]) FROM pg_roles WHERE rolname = public.skadia_db_role('skadia_readonly')`,
	).Scan(&canLogin, &roleConfig); err != nil {
		t.Fatalf("inspect skadia_readonly catalog entry: %v", err)
	}
	if !canLogin {
		t.Fatal("skadia_readonly must have rolcanlogin = true")
	}
	if !slices.Contains(roleConfig, "statement_timeout=5000") {
		t.Fatalf("skadia_readonly rolconfig = %v, want statement_timeout=5000", roleConfig)
	}

	var loginRole string
	t.Run("ephemeral_role", func(t *testing.T) {
		roPool := testdb.OpenReadonly(t)
		var currentUser, statementTimeout string
		if err := roPool.QueryRow(ctx,
			`SELECT current_user, session_user, current_setting('statement_timeout')`,
		).Scan(&currentUser, &loginRole, &statementTimeout); err != nil {
			t.Fatalf("query role metadata: %v", err)
		}
		if currentUser != dbrole.ForDatabase(dbrole.Readonly, adminPool.Config().ConnConfig.Database) {
			t.Fatalf("current_user = %q, want skadia_readonly", currentUser)
		}
		if !strings.HasPrefix(loginRole, "skadia_test_ro_") {
			t.Fatalf("session_user = %q, want skadia_test_ro_* prefix", loginRole)
		}
		if statementTimeout != "5s" {
			t.Fatalf("statement_timeout = %q, want 5s", statementTimeout)
		}

		// Positive check: whitelisted public table is readable.
		var segmentCount int
		if err := roPool.QueryRow(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM segments LIMIT 1) t`).Scan(&segmentCount); err != nil {
			t.Fatalf("readonly role should be able to select from segments: %v", err)
		}

		// Negative check: non-whitelisted table is denied with SQLSTATE 42501.
		var userCount int
		err := roPool.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&userCount)
		assertPGCode(t, err, "42501", "SELECT FROM users")

		// Negative check: DDL is denied with SQLSTATE 42501.
		_, err = roPool.Exec(ctx, `CREATE TABLE skadia_ro_should_fail (id INT)`)
		assertPGCode(t, err, "42501", "CREATE TABLE")
	})

	if loginRole == "" {
		t.Fatal("ephemeral loginRole was not captured by subtest")
	}
	var stillExists bool
	if err := adminPool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, loginRole).Scan(&stillExists); err != nil {
		t.Fatalf("check role cleanup: %v", err)
	}
	if stillExists {
		t.Fatalf("ephemeral role %q was not dropped by t.Cleanup", loginRole)
	}
}

func assertPGCode(t *testing.T, err error, wantCode, op string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s unexpectedly succeeded; want SQLSTATE %s", op, wantCode)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("%s returned non-PgError %T (%v); want SQLSTATE %s", op, err, err, wantCode)
	}
	if pgErr.Code != wantCode {
		t.Fatalf("%s returned SQLSTATE %s (%s); want %s", op, pgErr.Code, pgErr.Message, wantCode)
	}
}

func withoutEnv(env []string, key string) []string {
	prefix := key + "="
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

func TestOpenSharesOnePool(t *testing.T) {
	first := testdb.Open(t)
	if second := testdb.Open(t); second != first {
		t.Error("Open returned two pools")
	}
	own := testdb.OpenOwn(t)
	if own == first {
		t.Fatal("OpenOwn returned the shared pool")
	}
	own.Close()
	if err := first.Ping(t.Context()); err != nil {
		t.Errorf("shared pool after closing an own one: %v", err)
	}
}

// A connection that the test's own cleanup gives back must not count as kept.
func TestOpenWaitsAfterTheCleanupsOfTheTest(t *testing.T) {
	pool := testdb.Open(t)
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	testdb.Open(t)
}
