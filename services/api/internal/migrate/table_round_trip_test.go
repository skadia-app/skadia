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
	checkTableRoundTrip(t, []string{"geo_notices", "avalanche_reports", "weather_warnings"}, "geo_notice_switches", "geo_notices", "geo_notice_areas", "geo_notice_ways", "geo_notice_sources")
}

// Going back removes the avalanche reports and leaves everything else.
func TestMigration_AvalancheReports_RoundTrip(t *testing.T) {
	ctx := t.Context()
	files := map[string]string{}
	for _, way := range []string{"up", "down"} {
		files[way] = migrationSQL(t, "avalanche_reports", way)
	}
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	notice := func(source, kind string) {
		t.Helper()
		execRuleSQL(t, tx, `INSERT INTO geo_notice_sources (key) VALUES ($1) ON CONFLICT DO NOTHING`, source)
		execRuleSQL(t, tx, `INSERT INTO geo_notices (source_key, external_id, digest, kind, reason, activities, names, descriptions,
				publisher_id, publisher_name, license_name, license_uri, valid_from, valid_until, end_provisional, time_zone, first_day, one_way, source_updated_at)
			VALUES ($1, $2, '', $2, 'other', '{snow}', '{}', '{}', '1', 'Synthetic', 'Free', '', now(), now() + interval '1 day', false, 'UTC', current_date, false, now())`, source, kind)
	}
	stored := func() (names string) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT coalesce(string_agg(s.key || ' ' || coalesce(n.kind, '-'), ', ' ORDER BY s.key), '')
			FROM geo_notice_sources s LEFT JOIN geo_notices n ON n.source_key = s.key WHERE s.key LIKE 'avalanche%' OR s.key = 'synthetic'`).Scan(&names); err != nil {
			t.Fatal(err)
		}
		return names
	}
	execRuleSQL(t, tx, `DELETE FROM geo_notice_sources`)
	notice("synthetic", "closure")
	notice("avalanche_synthetic", "avalanche")
	execRuleSQL(t, tx, `INSERT INTO geo_notice_sources (key) VALUES ('weather_dwd');
		INSERT INTO geo_notices (source_key, external_id, digest, kind, reason, activities, names, descriptions,
			publisher_id, publisher_name, license_name, license_uri, valid_from, valid_until, end_provisional, time_zone, first_day, one_way, source_updated_at,level,weather)
		VALUES ('weather_dwd','one','','weather','other','{}','{}','{}','1','Synthetic','Free','',now(),now()+interval '1 day',false,'UTC',current_date,false,now(),1,'{}')`)
	execRuleSQL(t, tx, migrationSQL(t, "weather_warnings", "down"))
	if got := stored(); got != "avalanche_synthetic avalanche, synthetic closure" {
		t.Errorf("after weather rollback: %s", got)
	}
	var clean bool
	if err := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM geo_notice_sources WHERE key='weather_dwd')
		AND NOT EXISTS(SELECT FROM skadia_rules.class WHERE rel='geo_notice_switches')
		AND NOT EXISTS(SELECT FROM skadia_rules.registration_issues WHERE rel <> '_test_meta')
		AND (SELECT count(*) FROM skadia_rules.purpose WHERE task='maps' AND rel IN ('geo_notices','geo_notice_sources','geo_notice_areas'))=3`).Scan(&clean); err != nil || !clean {
		t.Fatalf("weather rollback changed shared access: %v", err)
	}
	execRuleSQL(t, tx, files["down"])
	if got := stored(); got != "synthetic closure" {
		t.Errorf("after going back: %s", got)
	}
	execRuleSQL(t, tx, files["up"])
	notice("avalanche_synthetic", "avalanche")
	if got := stored(); got != "avalanche_synthetic avalanche, synthetic closure" {
		t.Errorf("after going forward again: %s", got)
	}
}

func migrationSQL(t *testing.T, migration, way string) string {
	t.Helper()
	names, err := filepath.Glob("migrations/*_" + migration + "." + way + ".sql")
	if err != nil || len(names) != 1 {
		t.Fatalf("%s migration: %q, %v", way, names, err)
	}
	raw, err := os.ReadFile(names[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func migrationScripts(t *testing.T, migrations ...string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, migration := range migrations {
		for _, way := range []string{"up", "down"} {
			if sql := migrationSQL(t, migration, way); way == "up" {
				files[way] += sql
			} else {
				files[way] = sql + files[way]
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
