package database

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestAssistantAccessSaveAndReplace(t *testing.T) {
	db, userID := userTestDB(t)
	ctx := context.Background()

	if stored, err := db.GetAssistantAccess(ctx, userID); err != nil || stored != nil {
		t.Fatalf("access before saving = %+v, %v; want none", stored, err)
	}
	for _, want := range []AgentAccess{
		{ReadScopes: []string{"activities", "sql"}, WriteEnabled: true, AllowedWriteTools: []string{"rename_activity"}},
		{ReadScopes: []string{}, AllowedWriteTools: []string{}},
	} {
		if err := db.SaveAssistantAccess(ctx, userID, want); err != nil {
			t.Fatal(err)
		}
		got, err := db.GetAssistantAccess(ctx, userID)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(*got, want) {
			t.Fatalf("stored access = %+v, want %+v", *got, want)
		}
	}
	// A nil list is an empty list, never a missing right that reads as default.
	if err := db.SaveAssistantAccess(ctx, userID, AgentAccess{}); err != nil {
		t.Fatal(err)
	}
	if got, err := db.GetAssistantAccess(ctx, userID); err != nil || got == nil || len(got.ReadScopes) != 0 {
		t.Fatalf("empty access = %+v, %v", got, err)
	}
}

func TestAssistantAccessIgnoresElementsThatAreNoText(t *testing.T) {
	db, userID := userTestDB(t)
	ctx := context.Background()
	if err := insertAccess(ctx, db, userID, `["gear", 7, null, {"id": "tags"}, "later_scope"]`, `[false, "create_gear"]`); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetAssistantAccess(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	want := AgentAccess{ReadScopes: []string{"gear", "later_scope"}, AllowedWriteTools: []string{"create_gear"}}
	if !reflect.DeepEqual(*got, want) {
		t.Fatalf("access = %+v, want %+v", *got, want)
	}
}

func TestAgentAccessListsMustBeArrays(t *testing.T) {
	db, userID := userTestDB(t)
	for _, lists := range [][2]string{{`{"gear":true}`, `[]`}, {`[]`, `"create_gear"`}} {
		if err := insertAccess(context.Background(), db, userID, lists[0], lists[1]); err == nil || !strings.Contains(err.Error(), "_array") {
			t.Errorf("lists %v: error = %v, want a violated array check", lists, err)
		}
	}
}

func TestAgentAccessesBelongToTheirUser(t *testing.T) {
	db, owner := userTestDB(t)
	_, other := userTestDB(t)
	ctx := context.Background()
	if err := db.SaveAssistantAccess(ctx, owner, AgentAccess{ReadScopes: []string{"gear"}}); err != nil {
		t.Fatal(err)
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// A plain role that may use the table sees only what the policy shows.
	role := pgx.Identifier{"agent_access_reader_" + uuid.NewString()[:8]}.Sanitize()
	for _, stmt := range []string{
		`CREATE ROLE ` + role + ` NOLOGIN NOSUPERUSER NOBYPASSRLS`,
		`GRANT SELECT, INSERT, UPDATE ON agent_accesses TO ` + role,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	actAs := func(userID string) {
		t.Helper()
		// Plain roles may not call set_config.
		for _, stmt := range []string{`RESET ROLE`, `SELECT set_config('app.current_user_id', '` + userID + `', true)`, `SET LOCAL ROLE ` + role} {
			if _, err := tx.Exec(ctx, stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
	}
	for _, test := range []struct {
		name, user string
		want       int
	}{{"owner", owner, 1}, {"other user", other, 0}, {"no user", "", 0}} {
		actAs(test.user)
		var visible int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_accesses WHERE user_id = $1`, owner).Scan(&visible); err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if visible != test.want {
			t.Errorf("%s sees %d rows, want %d", test.name, visible, test.want)
		}
	}
	actAs(other)
	if _, err := tx.Exec(ctx, `INSERT INTO agent_accesses (user_id, kind, read_scopes) VALUES ($1, 'assistant', '[]')`, owner); err == nil {
		t.Error("a user stored rights for someone else")
	}
}

// The roles that run queries for the assistant must not see its rights.
func TestQueryRolesHaveNoRightOnAgentAccesses(t *testing.T) {
	pool := testdb.Open(t)
	for _, role := range []string{"skadia_readonly", "skadia_sql_agent"} {
		var granted bool
		if err := pool.QueryRow(context.Background(), `
			SELECT has_table_privilege(public.skadia_db_role($1), 'agent_accesses', 'SELECT, INSERT, UPDATE, DELETE')`,
			role).Scan(&granted); err != nil {
			t.Fatal(err)
		}
		if granted {
			t.Errorf("%s has a right on agent_accesses", role)
		}
	}
}

func insertAccess(ctx context.Context, db *DB, userID, scopes, tools string) error {
	return db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_accesses (user_id, kind, read_scopes, allowed_write_tools)
			VALUES ($1, 'assistant', $2::jsonb, $3::jsonb)`, userID, scopes, tools)
		return err
	})
}

func userTestDB(t *testing.T) (*DB, string) {
	t.Helper()
	pool := testdb.Open(t)
	userID := uuid.NewString()
	_, err := pool.Exec(context.Background(),
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "store-"+userID[:8], "store-"+userID[:8]+"@example.com")
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return &DB{Pool: pool}, userID
}
