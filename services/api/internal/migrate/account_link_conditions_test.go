package migrate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// References to another table are checked inside the rule. Only a reference whose
// target reads the written table again needs a query for each row. Both forms
// allow and refuse the same rows, also while an installation has the new
// generator and its previous rules.
func TestMigration_AccountLinkConditions(t *testing.T) {
	pool := testdb.OpenOwn(t)
	read := func(direction string) string {
		t.Helper()
		paths, err := filepath.Glob("migrations/*_account_link_conditions." + direction + ".sql")
		if err != nil || len(paths) != 1 {
			t.Fatalf("migration files: %v %v", paths, err)
		}
		sql, err := os.ReadFile(paths[0])
		if err != nil {
			t.Fatal(err)
		}
		return string(sql)
	}
	const byRow = `(SELECT polrelid, (m)[1] AS target FROM pg_policy, regexp_matches(pg_get_expr(polwithcheck,polrelid),
		'visible_row\(''([^'']+)''::regclass','g') m)`
	var own, other []string
	if err := pool.QueryRow(t.Context(), `SELECT array_agg(polrelid::regclass::text) FILTER (WHERE to_regclass(target)=polrelid),
		array_agg(polrelid::regclass||' -> '||target) FILTER (WHERE to_regclass(target)<>polrelid) FROM `+byRow+` refs`).Scan(&own, &other); err != nil {
		t.Fatal(err)
	}
	if len(own) == 0 || len(other) > 0 {
		t.Fatalf("checked for each row: %v refer to themselves, without need: %v", own, other)
	}

	up, down := read("up"), read("down")
	const install = `SELECT skadia_rules.apply_table(c) FROM skadia_rules.class c
		WHERE to_regclass(rel) IS NOT NULL AND rel NOT IN (SELECT rel FROM skadia_rules.applied) AND kind IN ('own','parent','mixed');`
	// The way back names no table, so that every rule is written again.
	previous := down + install + `DO $$ BEGIN
		IF (SELECT count(DISTINCT polrelid) FROM ` + byRow + ` refs)<40 THEN RAISE EXCEPTION 'the previous rules are missing'; END IF;
	END $$;`
	for _, tc := range []struct{ name, change string }{
		{"previous", previous},
		{"new generator with previous rules", previous + up},
		{"upgraded", previous + up + install},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := exerciseRules(t, pool, "tables", tc.change); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("only affected tables", func(t *testing.T) {
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context()) //nolint:errcheck
		execRuleSQL(t, tx, previous+"INSERT INTO skadia_rules.applied SELECT rel,'','' FROM skadia_rules.class ON CONFLICT DO NOTHING;"+up)
		var wrong []string
		if err := tx.QueryRow(t.Context(), `SELECT array_agg(c.rel) FROM skadia_rules.class c WHERE to_regclass(c.rel) IS NOT NULL
			AND (to_regclass(c.rel) IN (SELECT polrelid FROM `+byRow+` refs)) = (c.rel IN (SELECT rel FROM skadia_rules.applied))`).Scan(&wrong); err != nil || len(wrong) > 0 {
			t.Fatalf("tables installed again: %s, %v", strings.Join(wrong, ", "), err)
		}
	})
	t.Run("whole and part refer to each other", func(t *testing.T) {
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context()) //nolint:errcheck
		execRuleSQL(t, tx, `CREATE TABLE synthetic_whole(id int PRIMARY KEY, user_id uuid NOT NULL, part_id int);
			CREATE TABLE synthetic_part(id int PRIMARY KEY, whole_id int NOT NULL REFERENCES synthetic_whole(id));
			ALTER TABLE synthetic_whole ADD FOREIGN KEY (part_id) REFERENCES synthetic_part(id);
			INSERT INTO skadia_rules.class(rel,kind,col,parent) VALUES ('synthetic_whole','own','user_id',NULL),('synthetic_part','parent','whole_id','synthetic_whole');
			SELECT skadia_rules.apply_table(c) FROM skadia_rules.class c WHERE rel LIKE 'synthetic\_%';
			INSERT INTO synthetic_whole VALUES (1,gen_random_uuid()),(2,gen_random_uuid());
			INSERT INTO synthetic_part VALUES (1,1),(2,2);
			SELECT set_config('app.current_user_id',user_id::text,true) FROM synthetic_whole WHERE id=1;
			DO $$ BEGIN EXECUTE format('SET LOCAL ROLE %I',skadia_db_role('skadia_account')); END $$;
			UPDATE synthetic_whole SET part_id=1`)
		if _, err := tx.Exec(t.Context(), "UPDATE synthetic_whole SET part_id=2"); err == nil || !strings.Contains(err.Error(), "row-level security") {
			t.Fatalf("reference to the part of another account: %v", err)
		}
	})
}
