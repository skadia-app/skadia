package testdb_test

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The roles migrations create for a database belong to the whole server and
// outlive the database. The helper must remove each of them, whatever its
// name, and leave the roles of other databases alone.
func TestEmptyDSNDropsTheRolesOfItsDatabase(t *testing.T) {
	admin := testdb.Open(t)
	const marker = "Skadia database role for "
	surrounding := func() []string {
		t.Helper()
		rows, err := admin.Query(t.Context(), `SELECT rolname::text FROM pg_roles
			WHERE shobj_description(oid, 'pg_authid') = $1 || current_database() ORDER BY 1`, marker)
		if err != nil {
			t.Fatal(err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	before := surrounding()
	if len(before) == 0 {
		t.Fatal("the surrounding test database has no roles to compare")
	}
	var name, similar string
	var roles []string
	t.Cleanup(func() {
		if similar == "" {
			return
		}
		if _, err := admin.Exec(context.Background(), "DROP ROLE IF EXISTS "+pgx.Identifier{similar}.Sanitize()); err != nil {
			t.Errorf("drop the role with the similar mark: %v", err)
		}
	})
	t.Run("database with roles", func(t *testing.T) {
		dsn := testdb.EmptyDSN(t)
		parsed, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		name = strings.TrimPrefix(parsed.Path, "/")
		conn, err := pgx.Connect(t.Context(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background())
		// Stand-ins for the roles of the migrations: one per kind of name, the
		// second one with privileges inside the database and on the server.
		roles = []string{"skadia_request_" + name, "skadia_synthetic_owner_" + name}
		for _, role := range roles {
			ident := pgx.Identifier{role}.Sanitize()
			if _, err := conn.Exec(t.Context(), "CREATE ROLE "+ident+" NOLOGIN"); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Exec(t.Context(), "COMMENT ON ROLE "+ident+" IS '"+marker+name+"'"); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := conn.Exec(t.Context(), "GRANT USAGE ON SCHEMA public TO "+pgx.Identifier{roles[1]}.Sanitize()); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(t.Context(), "GRANT SET ON PARAMETER zero_damaged_pages TO "+pgx.Identifier{roles[1]}.Sanitize()); err != nil {
			t.Fatal(err)
		}
		// The role of a database whose name only starts the same.
		similar = "skadia_request_" + name + "b"
		ident := pgx.Identifier{similar}.Sanitize()
		if _, err := conn.Exec(t.Context(), "CREATE ROLE "+ident+" NOLOGIN"); err != nil {
			similar = ""
			t.Fatal(err)
		}
		if _, err := conn.Exec(t.Context(), "COMMENT ON ROLE "+ident+" IS '"+marker+name+"b'"); err != nil {
			t.Fatal(err)
		}
	})
	if name == "" {
		t.Fatal("the helper returned no database")
	}
	var left int
	if err := admin.QueryRow(t.Context(), `SELECT count(*) FROM pg_roles WHERE rolname = ANY($1)`, roles).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("%d of %d roles of the dropped database are left", left, len(roles))
	}
	var kept bool
	if err := admin.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM pg_roles WHERE rolname = $1)`, similar).Scan(&kept); err != nil || !kept {
		t.Fatalf("the role of a database with a similar name must stay: %v (%v)", kept, err)
	}
	if after := surrounding(); !slices.Equal(after, before) {
		t.Fatalf("the roles of the surrounding test database changed:\nbefore %v\nafter  %v", before, after)
	}
}
