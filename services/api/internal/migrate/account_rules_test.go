package migrate

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

//go:embed testdata/account_*.sql
var accountChecks embed.FS

func checkInventory(ctx context.Context, tx pgx.Tx) (int, error) {
	var expected, completed int
	var mismatch bool
	err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM expected),(SELECT count(*) FROM result),
        EXISTS(TABLE expected EXCEPT TABLE result)`).Scan(&expected, &completed, &mismatch)
	if err != nil {
		return 0, err
	}
	if expected == 0 || expected != completed || mismatch {
		return 0, fmt.Errorf("incomplete result set: got %d of %d", completed, expected)
	}
	return completed, nil
}

func exerciseRules(t *testing.T, pool *pgxpool.Pool, group, change string) (int, error) {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if change != "" {
		if _, err := tx.Exec(ctx, change); err != nil {
			t.Fatal(err)
		}
	}
	for _, script := range []string{"fixtures", group} {
		sql, err := accountChecks.ReadFile("testdata/account_" + script + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, string(sql)); err != nil {
			return 0, err
		}
	}
	if group == "tables" {
		var series, roles []string
		if err := tx.QueryRow(ctx, `SELECT ARRAY(SELECT rel FROM skadia_rules.class WHERE kind='series'),
            ARRAY(SELECT dbrole::text FROM skadia_rules.identities)`).Scan(&series, &roles); err != nil {
			t.Fatal(err)
		}
		for _, name := range series {
			if len(testdb.ChunkNames(t, tx, []string{name}, nil)) == 0 {
				t.Fatalf("missing partition under %s", name)
			}
		}
		if reached := testdb.SeriesGrantExceptions(t, tx, series, roles); len(reached) > 0 {
			return 0, fmt.Errorf("direct time series privileges: %v", reached)
		}
	}
	return checkInventory(ctx, tx)
}

func verifyRules(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, group := range []string{"tables", "rights", "shared"} {
		t.Run(group, func(t *testing.T) {
			n, err := exerciseRules(t, pool, group, "")
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: %d completed", group, n)
		})
	}
}

func TestMigration_AccountRules_Installed(t *testing.T) {
	pool := testdb.OpenOwn(t)
	verifyRules(t, pool)
	shared, err := accesssql.SharedAccountRules()
	if err != nil {
		t.Fatal(err)
	}
	var digest, current string
	if err := pool.QueryRow(t.Context(), `SELECT digest, md5($1::jsonb::text) FROM skadia_rules.predicate_revision`, shared).Scan(&digest, &current); err != nil || current != digest {
		t.Fatalf("add a migration setting the shared predicate digest to %s: %v", current, err)
	}
}

func TestMigration_AccountRules_NegativeControls(t *testing.T) {
	pool := testdb.OpenOwn(t)
	for _, tc := range []struct{ name, group, change, want string }{
		{"policy", "tables", "ALTER TABLE activities DISABLE ROW LEVEL SECURITY", "activities"},
		{"reference", "tables", "ALTER POLICY sk_rule_account ON best_efforts WITH CHECK (user_id=current_setting('app.current_user_id')::uuid)", "UPDATE best_efforts SET activity_id="},
		{"purpose", "rights", `DO $$ BEGIN EXECUTE format('GRANT SELECT ON users TO %I',skadia_db_role('sk_task_maps')); END $$`, "maps.users"},
		{"credential", "rights", `DO $$ BEGIN EXECUTE format('GRANT SELECT ON skadia_account.users TO %I',skadia_db_role('skadia_tool_ro')); END $$`, "tool_ro.users.password_hash"},
		{"owner key", "shared", `UPDATE skadia_rules.class SET predicates=jsonb_set(predicates,'{read}',
            to_jsonb(replace(predicates->>'read','t.created_by','t.id'))) WHERE rel='segments'`, "segments/private/owner"},
		{"scope", "shared", `UPDATE skadia_rules.class SET predicates=predicates||'{"read":"true"}' WHERE rel='segments'`, "private"},
		{"child opening", "shared", `UPDATE skadia_rules.class SET predicates=predicates-'open' WHERE rel='segment_versions'`, "new_field"},
		{"copy opening", "shared", `UPDATE skadia_rules.class SET predicates=predicates-'open' WHERE rel='target_object_search_projection'`, "new_field"},
		{"map DDL", "rights", "DROP EVENT TRIGGER skadia_map_ddl", "CREATE FUNCTION"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := exerciseRules(t, pool, tc.group, tc.change); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("negative control: %v", err)
			}
		})
	}
	t.Run("interrupted", func(t *testing.T) {
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if _, err := tx.Exec(t.Context(), `CREATE TEMP TABLE expected AS SELECT rel FROM skadia_rules.class;
            CREATE TEMP TABLE result AS SELECT rel FROM expected LIMIT 1`); err != nil {
			t.Fatal(err)
		}
		if _, err := checkInventory(t.Context(), tx); err == nil || !strings.Contains(err.Error(), "incomplete result set") {
			t.Fatal(err)
		}
	})
}

func installedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	db, err := database.New(t.Context(), testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := Run(t.Context(), db.Pool); err != nil {
		t.Fatal(err)
	}
	return db.Pool
}

func execRuleSQL(t *testing.T, db database.Querier, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// Compare definitions and grants by name. Object and role OIDs change on
// recreation, and internal creation order is irrelevant to the client.
func ruleSnapshot(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var entries []string
	if err := pool.QueryRow(t.Context(), `SELECT ARRAY(
        SELECT concat_ws('|','rule',rel,wanted) FROM skadia_rules.applied
        UNION ALL SELECT concat_ws('|','predicate',rel,predicates) FROM skadia_rules.class WHERE kind='shared'
        UNION ALL SELECT concat_ws('|','policy',tablename,policyname,cmd,roles,permissive,qual,with_check)
            FROM pg_policies WHERE schemaname='public' AND starts_with(policyname,'sk_rule_')
        UNION ALL SELECT concat_ws('|','view',schemaname,viewname,definition) FROM pg_views
            WHERE schemaname IN ('skadia_account','skadia_task')
        UNION ALL SELECT concat_ws('|','column',table_schema,table_name,column_name,grantee,privilege_type)
            FROM information_schema.column_privileges JOIN skadia_rules.identities ON dbrole=grantee
        UNION ALL SELECT concat_ws('|','function',signature,dbrole,has_function_privilege(dbrole,signature,'execute'))
            FROM skadia_rules.routine CROSS JOIN skadia_rules.identities
        ORDER BY 1)`).Scan(&entries); err != nil {
		t.Fatal(err)
	}
	return entries
}

// Intermediate schemas need the rules shipped with them. Before the segment
// profile migration the two version fields did not exist. Accept a historical
// rule set only if the entire document matches the installed revision.
func registerIntermediateTables(ctx context.Context, pool *pgxpool.Pool) error {
	current, err := accesssql.SharedAccountRules()
	if err != nil {
		return err
	}
	var shared []byte
	err = pool.QueryRow(ctx, `SELECT rules FROM skadia_rules.predicate_revision
        CROSS JOIN (
            -- The removed copy used the same segment predicates as a version,
            -- with a different parent key and a target-kind discriminator.
            SELECT $1::jsonb || jsonb_build_object('target_course_eligibility_projection',
                jsonb_object_agg(key, '(CASE t.target_kind WHEN ''segment'' THEN ' ||
                    replace(replace(substr(value,2,length(value)-2),'parent_t','p'),'t.segment_id','t.target_id') ||
                    ' ELSE false END)') ||
                '{"add":"true","remove":"true","write":"false",
                  "content":["compatibility_preset","activity_group","leaderboard_partition_template","deny_reason_code"]}'::jsonb
            ) AS former FROM jsonb_each_text($1::jsonb->'segment_versions') WHERE key IN ('read','open')
        ) previous
        CROSS JOIN LATERAL (SELECT replace(former::text,'FROM public.skadia_accounts WHERE deleted_at IS NOT NULL',
            'FROM users WHERE deleted_at IS NOT NULL')::jsonb AS prior) initial
        CROSS JOIN LATERAL (VALUES
            ($1::jsonb), (former), (prior),
            (jsonb_set(prior, '{segment_versions,content}',
                ($1::jsonb #> '{segment_versions,content}') - 'climb_type' - 'terrain_type'))
        ) AS revisions(rules)
        WHERE md5(rules::text) = digest`, current).Scan(&shared)
	if err != nil {
		return fmt.Errorf("match account rules for intermediate schema: %w", err)
	}
	return registerTablesWithRules(ctx, pool, shared)
}

// Install each intermediate version before testing the next schema change.
func TestMigration_AccountRules_FollowUp(t *testing.T) {
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := ensureSchemaMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	installed := false
	for _, m := range all {
		if err := applyPendingMigration(ctx, pool, m); err != nil {
			t.Fatalf("%s: release dependencies before changing protected columns and restore them afterwards: %v", m.name, err)
		}
		installed = installed || strings.HasSuffix(m.name, "_account_rules.up.sql")
		if installed {
			if err := registerIntermediateTables(ctx, pool); err != nil {
				t.Fatalf("install after %s: %v", m.name, err)
			}
		}
	}
	if !installed {
		t.Fatal("include the account rules migration before testing upgrades")
	}
	execRuleSQL(t, pool, "SELECT skadia_rules.release('segments'); ALTER TABLE segments ADD COLUMN extra text; SELECT skadia_rules.restore(); SELECT extra FROM skadia_account.segments LIMIT 0")
}

func TestMigration_AccountRules_RoundTrip(t *testing.T) {
	pool := installedPool(t)
	ctx := t.Context()
	before := ruleSnapshot(t, pool)
	execRuleSQL(t, pool, `CREATE TABLE synthetic_initial(user_id uuid);
        CREATE TABLE synthetic_policy(user_id uuid);
        CREATE TABLE synthetic_mixed(user_id uuid);
        INSERT INTO synthetic_mixed VALUES (NULL);
        INSERT INTO skadia_rules.class(rel,kind,col) VALUES ('synthetic_mixed','mixed','user_id')`)
	if err := Run(ctx, pool); err != nil {
		t.Fatal(err)
	}
	execRuleSQL(t, pool, `INSERT INTO synthetic_policy VALUES (gen_random_uuid()),(gen_random_uuid());
        CREATE POLICY later ON synthetic_policy USING (true) WITH CHECK (true);
        CREATE POLICY general ON synthetic_mixed USING (true) WITH CHECK (true)`)
	checkLimit := func(change string) {
		t.Helper()
		if _, err := exerciseRules(t, pool, "rights", change); err == nil || !strings.Contains(err.Error(), "Missing restrictive copy") {
			t.Fatalf("expected a missing restrictive policy: %v", err)
		}
	}
	checkLimit("")
	if err := Run(ctx, pool); err != nil {
		t.Fatal(err)
	}
	// The generated cases add two account rows alongside the general row
	// and exercise all four commands for each owner.
	if _, err := exerciseRules(t, pool, "tables", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := exerciseRules(t, pool, "tables", "DROP POLICY sk_rule_limit_account ON synthetic_mixed"); err == nil || !strings.Contains(err.Error(), "synthetic_mixed") {
		t.Fatalf("expected the other account to be visible without the read limit: %v", err)
	}
	checkLimit(`DROP POLICY sk_rule_limit_account ON synthetic_policy;
        DO $$ BEGIN
            EXECUTE format('SET LOCAL ROLE %I',skadia_db_role('skadia_account'));
            IF (SELECT count(*) FROM synthetic_policy)<>2 THEN RAISE EXCEPTION 'expected both rows without the limit'; END IF;
            INSERT INTO synthetic_policy VALUES (gen_random_uuid());
            RESET ROLE;
        END $$`)
	execRuleSQL(t, pool, `DO $$
        DECLARE owner_id uuid := (SELECT user_id FROM synthetic_policy LIMIT 1);
        BEGIN
            PERFORM set_config('app.current_user_id',owner_id::text,true);
            EXECUTE format('SET LOCAL ROLE %I',skadia_db_role('skadia_account'));
            IF (SELECT count(*) FROM synthetic_policy)<>1 OR EXISTS (
                SELECT FROM synthetic_policy WHERE user_id<>owner_id)
            THEN RAISE EXCEPTION 'expected only the current account'; END IF;
            BEGIN
                INSERT INTO synthetic_policy VALUES (gen_random_uuid());
                RAISE EXCEPTION 'expected the account check on insert';
            EXCEPTION WHEN insufficient_privilege THEN NULL;
            END;
            RESET ROLE;
        END $$;
        ALTER POLICY later ON synthetic_policy RENAME TO renamed;
        ALTER TABLE synthetic_initial RENAME TO synthetic_final`)
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	base := slices.IndexFunc(all, func(m embeddedMigration) bool { return strings.HasSuffix(m.name, "_account_register.up.sql") }) - 1
	if base < 0 {
		t.Fatal("missing register migration")
	}
	for _, m := range slices.Backward(all[base+1:]) {
		down, err := os.ReadFile(filepath.Join("migrations", strings.TrimSuffix(m.name, ".up.sql")+".down.sql"))
		if err != nil {
			t.Fatal(err)
		}
		execRuleSQL(t, pool, string(down))
	}
	execRuleSQL(t, pool, `DO $$ BEGIN
        IF (SELECT relrowsecurity FROM pg_class WHERE oid='synthetic_final'::regclass)
            OR NOT EXISTS (SELECT FROM pg_policy WHERE polrelid='synthetic_policy'::regclass
                AND polname='renamed' AND 0=ANY(polroles)) THEN RAISE EXCEPTION 'rollback after rename'; END IF;
        END $$; DROP TABLE synthetic_final, synthetic_policy, synthetic_mixed`)
	execRuleSQL(t, pool, "UPDATE schema_migrations SET version=$1", all[base].version)
	execRuleSQL(t, pool, `INSERT INTO users(username,registration_source) VALUES('sample-upgrade','test')`)
	if err := Run(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if after := ruleSnapshot(t, pool); !slices.Equal(before, after) {
		t.Fatalf("registration changed across upgrade (%d / %d)", len(before), len(after))
	}
	verifyRules(t, pool)
}

func migrationWarnings(run func()) string {
	var logs strings.Builder
	// Installing a structured logger also redirects the standard logger.
	defer log.SetFlags(log.Flags())
	defer log.SetOutput(log.Writer())
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	run()
	return strings.TrimSpace(logs.String())
}

func TestMigration_AccountRules_Installation(t *testing.T) {
	pool := installedPool(t)
	ctx := t.Context()
	current := func(want bool) {
		t.Helper()
		var got bool
		if err := pool.QueryRow(ctx, `SELECT ready AND target=(SELECT version FROM schema_migrations) AND NOT EXISTS (TABLE skadia_rules.released)
            FROM skadia_rules.installation`).Scan(&got); err != nil || got != want {
			t.Fatalf("current = %t, want %t: %v", got, want, err)
		}
	}
	runAgain := func() {
		t.Helper()
		if err := Run(ctx, pool); err != nil {
			t.Fatal(err)
		}
		current(true)
	}
	current(true)
	execRuleSQL(t, pool, `DO $$ BEGIN EXECUTE format('GRANT %I TO %I WITH INHERIT TRUE',
        skadia_db_role('skadia_tool_ro'),skadia_db_role('skadia_account')); END $$`)
	if err := Run(ctx, pool); err == nil || !strings.Contains(err.Error(), "remove memberships") {
		t.Fatalf("expected role membership rejection: %v", err)
	}
	execRuleSQL(t, pool, `DO $$ BEGIN EXECUTE format('REVOKE %I FROM %I',
        skadia_db_role('skadia_tool_ro'),skadia_db_role('skadia_account')); END $$`)
	var good bool
	execRuleSQL(t, pool, "CREATE TABLE startup AS SELECT xmin AS revision FROM skadia_rules.installation")
	runAgain()
	if err := pool.QueryRow(ctx, "SELECT revision=i.xmin FROM startup,skadia_rules.installation i").Scan(&good); err != nil || !good {
		t.Fatalf("unchanged installation rewritten: %v", err)
	}
	execRuleSQL(t, pool, `DROP TABLE startup;
        ALTER TABLE segments ADD COLUMN prior_access boolean;
        UPDATE skadia_rules.class SET predicates=jsonb_set(predicates,'{read}',to_jsonb('(t.prior_access)'::text)) WHERE rel='segments';
        SELECT skadia_rules.apply_table(c) FROM skadia_rules.class c WHERE rel='segments';
        SELECT skadia_rules.release('segments');
        ALTER TABLE segments DROP COLUMN prior_access`)
	runAgain()
	execRuleSQL(t, pool, "SELECT id FROM skadia_account.segments LIMIT 0")
	before := ruleSnapshot(t, pool)
	execRuleSQL(t, pool, `CREATE TABLE unchanged AS SELECT rel,xmin AS previous FROM skadia_rules.applied WHERE rel='activities';
        DROP POLICY sk_rule_account ON gear;
        DO $$ BEGIN EXECUTE format('GRANT SELECT ON users TO %I',skadia_db_role('skadia_account')); END $$;
        ALTER TABLE target_places DISABLE TRIGGER skadia_account_guard;
        CREATE FUNCTION interrupt_rules() RETURNS event_trigger LANGUAGE plpgsql AS $$
        BEGIN RAISE EXCEPTION 'installation interrupted'; END $$;
        CREATE EVENT TRIGGER interrupt_rules ON ddl_command_end WHEN TAG IN ('CREATE POLICY') EXECUTE FUNCTION interrupt_rules()`)
	if err := Run(ctx, pool); err == nil || !strings.Contains(err.Error(), "installation interrupted") {
		t.Fatalf("interruption: %v", err)
	}
	current(false)
	execRuleSQL(t, pool, "DROP EVENT TRIGGER interrupt_rules; DROP FUNCTION interrupt_rules()")
	runAgain()
	if !slices.Equal(before, ruleSnapshot(t, pool)) {
		t.Fatal("resume did not restore original grants and policies")
	}
	if err := pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM skadia_rules.applied a
        JOIN skadia_rules.class c USING(rel) WHERE actual<>skadia_rules.actual(c))
        AND EXISTS(SELECT FROM unchanged JOIN skadia_rules.applied a USING(rel) WHERE previous=a.xmin)
        AND EXISTS(SELECT FROM pg_trigger WHERE tgrelid='target_places'::regclass
            AND tgname='skadia_account_guard' AND tgenabled='O')`).Scan(&good); err != nil || !good {
		t.Fatalf("selective repair: %v", err)
	}
	execRuleSQL(t, pool, `UPDATE schema_migrations SET version=version+1; DROP POLICY sk_rule_account ON gear`)
	if err := Run(ctx, pool); err != nil {
		t.Fatal(err)
	}
	current(false)
	if err := pool.QueryRow(ctx, "SELECT EXISTS(SELECT FROM pg_policy WHERE polrelid='gear'::regclass AND polname='sk_rule_account')").Scan(&good); err != nil || good {
		t.Fatalf("older installer changed policies: %v", err)
	}
	execRuleSQL(t, pool, "UPDATE schema_migrations SET version=version-1; DROP TABLE unchanged")
	runAgain()
	execRuleSQL(t, pool, `CREATE TABLE synthetic_owner(id uuid PRIMARY KEY,user_id uuid NOT NULL);
        CREATE TABLE synthetic_child(id bigserial,activity_id uuid REFERENCES activities(id));
        ALTER TABLE synthetic_owner ADD COLUMN note text;
        ALTER TABLE synthetic_owner ENABLE ROW LEVEL SECURITY;
        CREATE POLICY by_owner ON synthetic_owner USING (user_id=current_setting('app.current_user_id')::uuid);
        DO $$ BEGIN EXECUTE format('GRANT SELECT ON synthetic_owner TO %I',skadia_db_role('skadia_request')); END $$;
        INSERT INTO synthetic_owner SELECT gen_random_uuid(),gen_random_uuid() FROM generate_series(1,2)`)
	runAgain()
	execRuleSQL(t, pool, `DO $$ BEGIN
        PERFORM set_config('app.current_user_id',(SELECT user_id::text FROM synthetic_owner LIMIT 1),true);
        EXECUTE format('SET LOCAL ROLE %I',skadia_db_role('skadia_request'));
        IF (SELECT count(*) FROM synthetic_owner)<>1 OR EXISTS (
            SELECT FROM synthetic_owner WHERE user_id<>current_setting('app.current_user_id')::uuid)
        THEN RAISE EXCEPTION 'expected only the current account after installation'; END IF;
    END $$`)
	execRuleSQL(t, pool, `DROP TABLE synthetic_owner; CREATE TABLE synthetic_owner(id uuid PRIMARY KEY,user_id uuid NOT NULL,note text)`)
	runAgain()
	if _, err := exerciseRules(t, pool, "tables", ""); err != nil {
		t.Fatal(err)
	}
	execRuleSQL(t, pool, `ALTER TABLE synthetic_owner RENAME TO synthetic_renamed;
        UPDATE skadia_rules.class SET rel='synthetic_renamed' WHERE rel='synthetic_owner';
        INSERT INTO synthetic_renamed SELECT gen_random_uuid(),gen_random_uuid(),CASE WHEN i=1 THEN 'test' END FROM generate_series(1,2) i;
        DO $$ BEGIN EXECUTE format('GRANT SELECT ON synthetic_renamed TO %I',skadia_db_role('skadia_request')); END $$;
        DO $$ BEGIN
            EXECUTE format('SET LOCAL ROLE %I',skadia_db_role('skadia_request'));
            IF EXISTS (TABLE synthetic_renamed) THEN RAISE EXCEPTION 'expected no rows without a policy'; END IF;
        END $$`)
	runAgain()
	if _, err := exerciseRules(t, pool, "rights", "DROP POLICY sk_rule_account ON synthetic_renamed"); err == nil || !strings.Contains(err.Error(), "policy on synthetic_renamed") {
		t.Fatalf("expected a missing policy diagnostic: %v", err)
	}
	execRuleSQL(t, pool, `CREATE POLICY synthetic_read ON synthetic_renamed USING (note='test');
        ALTER TABLE synthetic_renamed RENAME TO synthetic_owner;
        UPDATE skadia_rules.class SET rel='synthetic_owner' WHERE rel='synthetic_renamed'`)
	runAgain()
	execRuleSQL(t, pool, `DO $$ BEGIN
        EXECUTE format('SET LOCAL ROLE %I',skadia_db_role('skadia_request'));
        IF (SELECT count(*) FROM synthetic_owner)<>1 THEN RAISE EXCEPTION 'expected the filtered row'; END IF;
    END $$`)
	execRuleSQL(t, pool, `CREATE TABLE synthetic_manual(id bigserial, owner_id uuid);
        INSERT INTO skadia_rules.class(rel,kind,col) VALUES ('synthetic_manual','own','owner_id')`)
	t.Run("empty search path", func(t *testing.T) {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		execRuleSQL(t, conn, "SET search_path=''")
		execRuleSQL(t, conn, "CALL skadia_rules.apply_rules()")
		execRuleSQL(t, conn, "RESET search_path")
		if err := conn.QueryRow(ctx, `SELECT NOT EXISTS(SELECT rel FROM skadia_rules.class EXCEPT SELECT rel FROM skadia_rules.applied)
        AND bool_and(has_sequence_privilege(skadia_db_role('skadia_account'),seq,'USAGE'))
        FROM unnest(ARRAY['synthetic_manual_id_seq','synthetic_child_id_seq']) seq`).Scan(&good); err != nil || !good {
			t.Fatalf("installation with empty search path: %v", err)
		}
	})
	execRuleSQL(t, pool, `DELETE FROM skadia_rules.class WHERE rel='synthetic_manual';
        DROP VIEW osm_disk_usage;
        DROP FUNCTION pois_mvt(integer,integer,integer,json);
        CREATE TABLE osm2pgsql_properties(id int);
        CREATE TABLE osm_ways_noded(id int);
        CREATE TABLE synthetic_unknown(id uuid);
        CREATE TABLE synthetic_series(user_id uuid, ts timestamptz NOT NULL);
        SELECT create_hypertable('synthetic_series','ts');
        ALTER TABLE synthetic_owner ADD UNIQUE(id,user_id);
        ALTER TABLE synthetic_child ADD COLUMN owner_id uuid, ADD COLUMN actor uuid,
            ADD FOREIGN KEY (owner_id,actor) REFERENCES synthetic_owner(id,user_id);
        INSERT INTO skadia_rules.class(rel,kind) VALUES ('synthetic_removed','system')`)
	warning := migrationWarnings(runAgain)
	t.Log(warning)
	if strings.Contains(warning, "\n") || !strings.Contains(warning, "objects were skipped") ||
		strings.Contains(warning, "osm2pgsql_properties") || strings.Contains(warning, "osm_ways_noded") {
		t.Fatalf("unexpected installation warning: %s", warning)
	}
	for _, name := range []string{"synthetic_unknown", "synthetic_series", "synthetic_child", "synthetic_removed", "synthetic_manual", "osm_disk_usage", "pois_mvt"} {
		if !strings.Contains(warning, name) {
			t.Fatalf("missing %s in %s", name, warning)
		}
	}
	if err := pool.QueryRow(ctx, `SELECT count(DISTINCT rel)=5 AND
        NOT EXISTS (SELECT FROM pg_policy WHERE polrelid IN ('synthetic_child'::regclass,'synthetic_manual'::regclass))
        AND NOT EXISTS (SELECT FROM skadia_rules.identities CROSS JOIN
            unnest(ARRAY['synthetic_child_id_seq','synthetic_manual_id_seq']) seq WHERE has_sequence_privilege(dbrole,seq,'USAGE')) AND
        (SELECT count(*)=2 FROM skadia_rules.class WHERE kind='system' AND rel IN ('osm2pgsql_properties','osm_ways_noded')) AND NOT EXISTS (
            SELECT FROM skadia_rules.identities CROSS JOIN unnest(ARRAY['synthetic_unknown','synthetic_series','synthetic_child','synthetic_manual','osm2pgsql_properties','osm_ways_noded']) tab
            WHERE has_any_column_privilege(dbrole,tab,'SELECT,INSERT,UPDATE,REFERENCES') OR has_table_privilege(dbrole,tab,'DELETE'))
        FROM skadia_rules.registration_issues WHERE rel LIKE 'synthetic_%'`).Scan(&good); err != nil || !good {
		t.Fatalf("classify new objects and references before granting access: %v", err)
	}
}

func TestMigration_AccountRules_Release(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	execRuleSQL(t, tx, "SAVEPOINT step")
	paths, err := filepath.Glob("migrations/*_account_sport_colors.down.sql")
	if err != nil || len(paths) != 1 {
		t.Fatalf("older migration: %v", err)
	}
	down, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, string(down)); err == nil {
		t.Fatal("altered a column still used by a view")
	} else if pg, ok := errors.AsType[*pgconn.PgError](err); !ok || pg.Code != "2BP01" || !strings.Contains(pg.Message, "sport_colors") {
		t.Fatalf("unreleased view: %v", err)
	}
	execRuleSQL(t, tx, "ROLLBACK TO step; SELECT sport_colors FROM skadia_account.users LIMIT 0")
	execRuleSQL(t, tx, "SELECT skadia_rules.release('users','segments')")
	execRuleSQL(t, tx, string(down))
	execRuleSQL(t, tx, `ALTER TABLE segments ADD COLUMN temporary_field text;
        SELECT skadia_rules.restore();
        SELECT temporary_field FROM skadia_account.segments LIMIT 0;
        SELECT skadia_rules.release('segments');
        ALTER TABLE segments DROP COLUMN temporary_field;
        SELECT skadia_rules.restore()`)
	var inconsistent []string
	if err := tx.QueryRow(ctx, `SELECT ARRAY(SELECT rel FROM skadia_rules.class c JOIN skadia_rules.applied USING(rel)
        WHERE actual<>skadia_rules.actual(c) OR wanted<>skadia_rules.wanted(c) UNION SELECT rel FROM skadia_rules.released)`).Scan(&inconsistent); err != nil || len(inconsistent) > 0 {
		t.Fatalf("after restore: %v %v", inconsistent, err)
	}
	execRuleSQL(t, tx, `INSERT INTO users (username,registration_source) VALUES ('sample-restored','test');
        SELECT set_config('app.current_user_id',id::text,true) FROM users WHERE username='sample-restored';
        DO $$ BEGIN EXECUTE format('SET LOCAL ROLE %I',skadia_db_role('skadia_account')); END $$;
        INSERT INTO skadia_account.segments (created_by,name,visibility) VALUES
            (current_setting('app.current_user_id')::uuid,'Example','private')`)
}
