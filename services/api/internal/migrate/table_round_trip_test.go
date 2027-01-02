package migrate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_AgentRouteReferences_RoundTrip(t *testing.T) {
	checkTableRoundTrip(t, []string{"agent_route_references", "route_preview_labels"}, "agent_route_references")
}

func TestMigration_GeoNotices_RoundTrip(t *testing.T) {
	checkTableRoundTrip(t, []string{"geo_notices"}, "geo_notices", "geo_notice_areas", "geo_notice_ways", "geo_notice_sources")
}

func migrationScripts(t *testing.T, migrations ...string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, migration := range migrations {
		for _, way := range []string{"up", "down"} {
			names, err := filepath.Glob("migrations/*_" + migration + "." + way + ".sql")
			if err != nil || len(names) != 1 {
				t.Fatalf("%s migration: %q, %v", way, names, err)
			}
			raw, err := os.ReadFile(names[0])
			if err != nil {
				t.Fatal(err)
			}
			if way == "up" {
				files[way] += string(raw)
			} else {
				files[way] = string(raw) + files[way]
			}
		}
	}
	return files
}

// checkTableRoundTrip checks a migration that creates tables, followed by those
// that change them later: going back removes the tables with their entries in
// the access register, and going forward again restores the same rights.
func checkTableRoundTrip(t *testing.T, migrations []string, tables ...string) {
	t.Helper()
	ctx := t.Context()
	files := migrationScripts(t, migrations...)
	shared, err := accesssql.SharedAccountRules()
	if err != nil {
		t.Fatal(err)
	}
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	state := func() (rights string, present, entries, issues int) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT
			COALESCE((SELECT string_agg(concat_ws(' | ', c.relname, c.relrowsecurity, c.relacl::text,
				(SELECT string_agg(concat_ws(' ', a.attname, a.attacl::text), ',' ORDER BY a.attnum) FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attnum > 0),
				(SELECT string_agg(concat_ws(' ', p.polname, p.polcmd, p.polroles::regrole[]::text, pg_get_expr(p.polqual, c.oid), pg_get_expr(p.polwithcheck, c.oid)), ',' ORDER BY p.polname) FROM pg_policy p WHERE p.polrelid = c.oid)), E'\n' ORDER BY c.relname)
				FROM pg_class c WHERE c.relnamespace = 'public'::regnamespace AND c.relname = ANY($1)), ''),
			(SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename = ANY($1)),
			(SELECT count(*) FROM skadia_rules.class WHERE rel = ANY($1))
				+ (SELECT count(*) FROM skadia_rules.purpose WHERE rel = ANY($1))
				+ (SELECT count(*) FROM skadia_rules.tool_limit WHERE rel = ANY($1)),
			(SELECT count(*) FROM skadia_rules.registration_issues WHERE rel <> '_test_meta')`, tables).Scan(&rights, &present, &entries, &issues); err != nil {
			t.Fatal(err)
		}
		return rights, present, entries, issues
	}
	before, present, listed, issues := state()
	if present != len(tables) || listed < len(tables) || issues != 0 {
		t.Fatalf("installed: %d tables, %d entries, %d issues, rights\n%s", present, listed, issues, before)
	}
	execRuleSQL(t, tx, files["down"])
	if _, present, entries, issues := state(); present != 0 || entries != 0 || issues != 0 {
		t.Errorf("after going back: %d tables, %d entries, %d issues", present, entries, issues)
	}
	execRuleSQL(t, tx, files["up"])
	execRuleSQL(t, tx, `SELECT skadia_rules.register_tables($1::jsonb)`, shared)
	// The next start applies the rules of what was released.
	execRuleSQL(t, tx, `SELECT skadia_rules.restore()`)
	if rights, _, entries, issues := state(); rights != before || entries != listed || issues != 0 {
		t.Errorf("after going forward again: %d entries, %d issues, rights\n%s\nwant\n%s", entries, issues, rights, before)
	}
}

func TestMigration_AgentOperations_RoundTrip(t *testing.T) {
	checkTableRoundTrip(t, []string{"agent_operations"}, "agent_operations")
}
