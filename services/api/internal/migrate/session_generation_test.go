package migrate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Going back removes the column with its rights, and going forward again
// restores both. Accounts start with the first generation.
func TestMigration_SessionGeneration_RoundTrip(t *testing.T) {
	ctx := t.Context()
	files := map[string]string{}
	for _, way := range []string{"up", "down"} {
		names, err := filepath.Glob("migrations/*_session_generation." + way + ".sql")
		if err != nil || len(names) != 1 {
			t.Fatalf("%s migration: %q, %v", way, names, err)
		}
		raw, err := os.ReadFile(names[0])
		if err != nil {
			t.Fatal(err)
		}
		files[way] = string(raw)
	}
	shared, err := accesssql.SharedAccountRules()
	if err != nil {
		t.Fatal(err)
	}
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// The rights cover the table, the views on it and the sign-in codes.
	state := func() (rights string, named, issues int) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT
			(SELECT string_agg(concat_ws(' ', c.relnamespace::regnamespace, c.relname, (SELECT string_agg(r::text, ',' ORDER BY r::text) FROM unnest(c.relacl) r),
				(SELECT string_agg(concat_ws(' ', a.attname, (SELECT string_agg(r::text, ',' ORDER BY r::text) FROM unnest(a.attacl) r)), ',' ORDER BY a.attname)
				   FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped)), E'\n' ORDER BY c.relnamespace, c.relname)
			 FROM pg_class c WHERE c.relname IN ('users', 'auth_codes', 'skadia_accounts') AND c.relkind IN ('r', 'v')
			   AND c.relnamespace IN ('public'::regnamespace, 'skadia_account'::regnamespace, 'skadia_task'::regnamespace)),
			(SELECT count(*) FROM skadia_rules.purpose WHERE rights LIKE '%session_generation%' OR task = 'admin' AND rel = 'auth_codes'),
			(SELECT count(*) FROM skadia_rules.registration_issues WHERE rel <> '_test_meta')`).Scan(&rights, &named, &issues); err != nil {
			t.Fatal(err)
		}
		return rights, named, issues
	}
	before, named, issues := state()
	if named != 3 || issues != 0 {
		t.Fatalf("installed: %d entries, %d issues", named, issues)
	}
	var tools int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM information_schema.column_privileges
		WHERE column_name = 'session_generation' AND grantee LIKE 'skadia_tool%'`).Scan(&tools); err != nil || tools != 0 {
		t.Errorf("installed: %d rights of the assistant's queries, %v", tools, err)
	}
	execRuleSQL(t, tx, files["down"])
	if _, named, issues := state(); named != 0 || issues != 0 {
		t.Errorf("after going back: %d entries, %d issues", named, issues)
	}
	var exposed int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE column_name = 'session_generation'`).Scan(&exposed); err != nil || exposed != 0 {
		t.Errorf("after going back: %d columns, %v", exposed, err)
	}
	const admin = `public.skadia_db_role('sk_task_admin')`
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM information_schema.table_privileges
		WHERE table_name = 'auth_codes' AND grantee = `+admin).Scan(&exposed); err != nil || exposed != 0 {
		t.Errorf("after going back: %d rights of the administration on sign-in codes, %v", exposed, err)
	}
	execRuleSQL(t, tx, `INSERT INTO users (username, registration_source) VALUES ('synthetic before', 'test')`)
	execRuleSQL(t, tx, files["up"])
	execRuleSQL(t, tx, `SELECT skadia_rules.register_tables($1::jsonb)`, shared)
	// The next start applies the rules that have changed.
	execRuleSQL(t, tx, `SELECT skadia_rules.release('users', 'auth_codes')`)
	execRuleSQL(t, tx, `SELECT skadia_rules.restore()`)
	if rights, again, issues := state(); rights != before || again != named || issues != 0 {
		t.Errorf("after going forward again: %d entries, %d issues, rights\n%s\nwant\n%s", again, issues, rights, before)
	}
	var generation int
	if err := tx.QueryRow(ctx, `SELECT session_generation FROM users WHERE username = 'synthetic before'`).Scan(&generation); err != nil || generation != 0 {
		t.Errorf("generation of an earlier account: %d, %v", generation, err)
	}
}
