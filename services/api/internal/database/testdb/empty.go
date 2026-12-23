package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
)

// EmptyDSN creates an empty database next to the per-worktree test database
// and returns its DSN. The database and the login roles its migrations
// create are dropped after the test, so close pools in a t.Cleanup
// registered after this call.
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
		if _, err := admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop database: %v", err)
			return
		}
		for _, base := range []string{dbrole.Readonly, dbrole.Tiles, dbrole.SQLAgent} {
			if _, err := admin.Exec(ctx, "DROP ROLE IF EXISTS "+dbrole.ForDatabase(base, name)); err != nil {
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
