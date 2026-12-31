package migrate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Going back removes the table with its entries in the access register, and
// going forward again restores the same rights.
func TestMigration_AgentRouteReferences_RoundTrip(t *testing.T) {
	ctx := t.Context()
	files := map[string]string{}
	for _, way := range []string{"up", "down"} {
		names, err := filepath.Glob("migrations/*_agent_route_references." + way + ".sql")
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
	state := func() (rights string, entries, issues int) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT
			COALESCE((SELECT concat_ws(' | ', c.relrowsecurity, c.relacl::text,
				(SELECT string_agg(concat_ws(' ', a.attname, a.attacl::text), ',' ORDER BY a.attnum) FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attnum > 0),
				(SELECT string_agg(concat_ws(' ', p.polname, p.polcmd, p.polroles::regrole[]::text, pg_get_expr(p.polqual, c.oid), pg_get_expr(p.polwithcheck, c.oid)), ',' ORDER BY p.polname) FROM pg_policy p WHERE p.polrelid = c.oid))
				FROM pg_class c WHERE c.oid = to_regclass('public.agent_route_references')), ''),
			(SELECT count(*) FROM skadia_rules.class WHERE rel = 'agent_route_references')
				+ (SELECT count(*) FROM skadia_rules.purpose WHERE rel = 'agent_route_references')
				+ (SELECT count(*) FROM skadia_rules.tool_limit WHERE rel = 'agent_route_references'),
			(SELECT count(*) FROM skadia_rules.registration_issues WHERE rel <> '_test_meta')`).Scan(&rights, &entries, &issues); err != nil {
			t.Fatal(err)
		}
		return rights, entries, issues
	}
	before, listed, issues := state()
	if before == "" || listed == 0 || issues != 0 {
		t.Fatalf("installed: %q, %d entries, %d issues", before, listed, issues)
	}
	execRuleSQL(t, tx, files["down"])
	if rights, entries, issues := state(); rights != "" || entries != 0 || issues != 0 {
		t.Errorf("after going back: %q, %d entries, %d issues", rights, entries, issues)
	}
	execRuleSQL(t, tx, files["up"])
	execRuleSQL(t, tx, `SELECT skadia_rules.register_tables($1::jsonb)`, shared)
	// The next start applies the rules of what was released.
	execRuleSQL(t, tx, `SELECT skadia_rules.restore()`)
	if rights, entries, issues := state(); rights != before || entries != listed || issues != 0 {
		t.Errorf("after going forward again: %d entries, %d issues, rights\n%s\nwant\n%s", entries, issues, rights, before)
	}
}
