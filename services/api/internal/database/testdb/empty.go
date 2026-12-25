package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"
)

// EmptyDSN creates an empty database next to the per-worktree test database
// and returns its DSN. The database and the roles its migrations create are
// dropped after the test, so close pools in a t.Cleanup registered after
// this call.
func EmptyDSN(t testing.TB) string {
	t.Helper()
	admin := Open(t)
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "skadia_test_" + hex.EncodeToString(suffix[:])
	if _, err := admin.Exec(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		// Match the shell collector: capture marked, unprivileged role identities
		// before dropping the database, then resolve only those identities.
		rows, err := admin.Query(ctx, `SELECT oid FROM pg_roles
			WHERE shobj_description(oid, 'pg_authid') = 'Skadia database role for ' || $1
			AND NOT (rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls)`, name)
		if err != nil {
			t.Errorf("list database role identities: %v", err)
			return
		}
		roleOIDs, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Errorf("list database role identities: %v", err)
			return
		}
		if _, err := admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop database: %v", err)
			return
		}
		rows, err = admin.Query(ctx, `SELECT rolname FROM pg_roles
			WHERE oid = ANY($1::oid[])
			AND NOT EXISTS (SELECT FROM pg_database WHERE datname = $2)`, roleOIDs, name)
		if err != nil {
			t.Errorf("list database roles: %v", err)
			return
		}
		roles, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Errorf("list database roles: %v", err)
			return
		}
		for _, role := range roles {
			if _, err := admin.Exec(ctx, "DROP ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
				t.Errorf("drop database role: %v", err)
			}
		}
	})
	dsn, err := url.Parse(RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	dsn.Path = "/" + name
	dsn.RawPath = ""
	q := dsn.Query()
	q.Del("dbname")
	q.Del("database")
	dsn.RawQuery = q.Encode()
	return dsn.String()
}
