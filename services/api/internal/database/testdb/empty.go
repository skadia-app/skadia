package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// EmptyDSN creates an empty database next to the per-worktree test database
// and returns its DSN. The database and the roles its migrations create are
// dropped after the test, so close pools in a t.Cleanup registered after
// this call.
func EmptyDSN(t testing.TB) string {
	t.Helper()
	dsn, drop, err := newDatabase(t.Context(), Open(t), RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := drop(); err != nil {
			t.Error(err)
		}
	})
	return dsn
}

// DropInstallation removes the database of dsn, which EmptyDSN created, and
// its roles, so that nothing of the installation is left on the server.
func DropInstallation(t testing.TB, dsn string) {
	t.Helper()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test URL")
	}
	if err := dropDatabase(t.Context(), Open(t), cfg.Database); err != nil {
		t.Fatal(err)
	}
}

// RunInDatabase gives a package its own schema history without modifying
// the database that the rest of the test suite uses.
func RunInDatabase(m *testing.M, install func(context.Context, *pgxpool.Pool) error) (code int) {
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		return m.Run()
	}
	if err := ValidateDSN(base, os.Getenv("DATABASE_URL")); err != nil {
		panic(err)
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, base)
	if err != nil {
		panic(err)
	}
	defer admin.Close()
	dsn, drop, err := newDatabase(ctx, admin, base)
	if err != nil {
		panic(err)
	}
	defer func() {
		if err := drop(); err != nil {
			panic(err)
		}
	}()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		panic(err)
	}
	defer pool.Close()
	if err := install(ctx, pool); err != nil {
		panic(err)
	}
	for _, key := range []string{"TEST_DATABASE_URL", "DATABASE_URL"} {
		if err := os.Setenv(key, dsn); err != nil {
			panic(err)
		}
	}
	return m.Run()
}

// newDatabase creates an empty database with an unused name.
func newDatabase(ctx context.Context, admin *pgxpool.Pool, base string) (string, func() error, error) {
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", nil, err
	}
	name := "skadia_test_" + hex.EncodeToString(suffix[:])
	dsn, err := createDatabase(ctx, admin, base, name)
	if err != nil {
		return "", nil, err
	}
	return dsn, func() error { return dropDatabase(context.Background(), admin, name) }, nil
}

// createDatabase creates an empty database next to base and returns its DSN.
func createDatabase(ctx context.Context, admin *pgxpool.Pool, base, name string) (string, error) {
	dsn, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		return "", fmt.Errorf("create database: %w", err)
	}
	dsn.Path = "/" + name
	dsn.RawPath = ""
	q := dsn.Query()
	q.Del("dbname")
	q.Del("database")
	dsn.RawQuery = q.Encode()
	return dsn.String(), nil
}

// dropDatabase drops a database, if it still exists, and the roles its migrations
// created.
func dropDatabase(ctx context.Context, admin *pgxpool.Pool, name string) error {
	// Match the shell collector: capture marked, unprivileged role identities
	// before dropping the database, then resolve only those identities.
	rows, err := admin.Query(ctx, `SELECT oid FROM pg_roles
		WHERE shobj_description(oid, 'pg_authid') = 'Skadia database role for ' || $1
		AND NOT (rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls)`, name)
	if err != nil {
		return fmt.Errorf("list database role identities: %w", err)
	}
	roleOIDs, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		return fmt.Errorf("list database role identities: %w", err)
	}
	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
		return fmt.Errorf("drop database: %w", err)
	}
	rows, err = admin.Query(ctx, `SELECT rolname FROM pg_roles
		WHERE oid = ANY($1::oid[])
		AND NOT EXISTS (SELECT FROM pg_database WHERE datname = $2)`, roleOIDs, name)
	if err != nil {
		return fmt.Errorf("list database roles: %w", err)
	}
	roles, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list database roles: %w", err)
	}
	for _, role := range roles {
		// A role can hold rights on the server itself, such as setting a parameter.
		if _, err := admin.Exec(ctx, "DROP OWNED BY "+pgx.Identifier{role}.Sanitize()); err != nil {
			return fmt.Errorf("revoke rights of database role: %w", err)
		}
		if _, err := admin.Exec(ctx, "DROP ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
			return fmt.Errorf("drop database role: %w", err)
		}
	}
	return nil
}
