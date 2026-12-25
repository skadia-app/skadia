package migrations_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// TestMigration_AgentAccesses_RoundTrip takes the table back and forth as an
// owner without superuser rights. A forced policy hides every row from such
// an owner, which a run as superuser would never show.
func TestMigration_AgentAccesses_RoundTrip(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	upSQL := readMigrationFileBySuffix(t, "_agent_accesses.up.sql")
	downSQL := readMigrationFileBySuffix(t, "_agent_accesses.down.sql")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%.80s: %v", sql, err)
		}
	}

	created := time.Date(2020, 2, 3, 4, 5, 6, 0, time.UTC)
	updated := created.Add(48 * time.Hour)
	withText, withoutText, withoutRow := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, userID := range []string{withText, withoutText, withoutRow} {
		exec(`INSERT INTO users (id, username, email, password_hash) VALUES ($1, $2, $3, 'hash')`,
			userID, "access_"+userID[:8], "access_"+userID[:8]+"@example.test")
	}
	exec(`INSERT INTO agent_accesses (user_id, kind, read_scopes, write_enabled, allowed_write_tools, created_at, updated_at) VALUES
		($1, 'assistant', '["gear", "documents_text"]', true, '["create_gear", "later_tool"]', $3, $4),
		($2, 'assistant', '[]', false, '[]', $3, $4)`, withText, withoutText, created, updated)

	owner := pgx.Identifier{"agent_access_owner_" + uuid.NewString()[:8]}.Sanitize()
	exec(`CREATE ROLE ` + owner + ` NOLOGIN NOSUPERUSER NOBYPASSRLS`)
	exec(`GRANT USAGE, CREATE ON SCHEMA public TO ` + owner)
	exec(`GRANT REFERENCES ON users TO ` + owner)
	exec(`GRANT EXECUTE ON FUNCTION public.skadia_db_role(text, text) TO ` + owner)
	exec(`ALTER TABLE agent_accesses OWNER TO ` + owner)

	count := func(table string) (rows int) {
		t.Helper()
		exec(`RESET ROLE`)
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	rows := count("agent_accesses")

	exec(`SET LOCAL ROLE ` + owner)
	exec(downSQL)
	if got := count("chat_user_preferences"); got != rows {
		t.Fatalf("down copied %d of %d rows", got, rows)
	}
	var expose, write, same bool
	var tools string
	if err := tx.QueryRow(ctx, `
		SELECT chat_expose_document_extracted_data, chat_write_tools_enabled, chat_allowed_write_tools::text,
		       created_at = $2 AND updated_at = $3
		FROM chat_user_preferences WHERE user_id = $1`, withText, created, updated).Scan(&expose, &write, &tools, &same); err != nil {
		t.Fatal(err)
	}
	if !expose || !write || tools != `["create_gear", "later_tool"]` || !same {
		t.Fatalf("old row = %v %v %s, timestamps kept %v", expose, write, tools, same)
	}

	// Negative control: with the forced policy still on, the copy is empty and
	// the settings are gone.
	const unforce = `ALTER TABLE chat_user_preferences NO FORCE ROW LEVEL SECURITY;`
	if !strings.Contains(upSQL, unforce) {
		t.Fatal("the migration does not lift the forced policy")
	}
	exec(`SAVEPOINT forced`)
	exec(`SET LOCAL ROLE ` + owner)
	exec(strings.Replace(upSQL, unforce, "", 1))
	if got := count("agent_accesses"); got != 0 {
		t.Fatalf("copy under the forced policy kept %d rows, the owner role proves nothing", got)
	}
	exec(`ROLLBACK TO SAVEPOINT forced`)

	exec(`SET LOCAL ROLE ` + owner)
	exec(upSQL)
	if got := count("agent_accesses"); got != rows {
		t.Fatalf("up copied %d of %d rows", got, rows)
	}
	const all = `["activities", "health", "gear", "documents", "photos", "planning", "routes", "tags", "sql"`
	for userID, want := range map[string]string{
		withText:    all + `, "documents_text"] true ["create_gear", "later_tool"] true`,
		withoutText: all + `] false [] true`,
	} {
		var got string
		if err := tx.QueryRow(ctx, `
			SELECT format('%s %s %s %s', read_scopes, write_enabled::text, allowed_write_tools,
			              (created_at = $2 AND updated_at = $3)::text)
			FROM agent_accesses WHERE user_id = $1 AND kind = 'assistant'`, userID, created, updated).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("access = %s\nwant     %s", got, want)
		}
	}
	var extra int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_accesses WHERE user_id = $1`, withoutRow).Scan(&extra); err != nil {
		t.Fatal(err)
	}
	if extra != 0 {
		t.Error("a user without settings got a row")
	}
	var rls string
	if err := tx.QueryRow(ctx, `
		SELECT format('%s %s', relrowsecurity::text, relforcerowsecurity::text) FROM pg_class WHERE oid = 'agent_accesses'::regclass`).Scan(&rls); err != nil {
		t.Fatal(err)
	}
	if rls != "true true" {
		t.Errorf("row security enabled and forced = %s", rls)
	}
}
