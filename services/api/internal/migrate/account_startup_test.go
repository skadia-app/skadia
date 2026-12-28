package migrate

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Compare grants by principal and object name, including the legacy logins.
// Role attributes, memberships, object ownership and public grants together
// determine inherited access. Check the effective exceptions separately.
func startupGrants(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	return textRows(t, pool, `
 WITH principals AS (
 SELECT r.* FROM pg_roles r WHERE shobj_description(r.oid,'pg_authid')='Skadia database role for '||current_database()
 OR r.rolname IN (SELECT dbrole FROM skadia_rules.identities)
 ), objects AS (
 SELECT 'schema '||nspname AS obj,nspowner AS owner,nspacl AS acl FROM pg_namespace WHERE nspname IN ('public','dem','skadia_account','skadia_task','skadia_rules')
 UNION ALL SELECT 'database',datdba,datacl FROM pg_database WHERE datname=current_database()
 UNION ALL SELECT 'relation '||c.oid::regclass,c.relowner,c.relacl FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname IN ('public','dem','skadia_account','skadia_task','skadia_rules') AND relkind IN ('r','p','v','m','S')
 UNION ALL SELECT 'column '||c.oid::regclass||'.'||a.attname,c.relowner,a.attacl FROM pg_class c JOIN pg_attribute a ON c.oid=a.attrelid
 WHERE a.attacl IS NOT NULL AND NOT a.attisdropped
 UNION ALL SELECT 'function '||p.oid::regprocedure,p.proowner,coalesce(p.proacl,acldefault('f',p.proowner))
 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname IN ('public','dem','skadia_account','skadia_task','skadia_rules')
 )
 SELECT 'role '||rolname, (to_jsonb(r)-'rolpassword'-'oid')::text FROM principals r
 UNION ALL SELECT concat_ws(' ','membership',m.roleid::regrole,m.member::regrole,m.grantor::regrole),
 concat_ws(' ',m.admin_option,m.inherit_option,m.set_option) FROM pg_auth_members m
 WHERE m.member IN (SELECT oid FROM principals) OR m.roleid IN (SELECT oid FROM principals)
 UNION ALL SELECT 'owner '||obj,owner::regrole::text FROM objects WHERE obj NOT LIKE 'column %'
 UNION ALL SELECT concat_ws(' ',obj,a.grantee::regrole,a.privilege_type),concat_ws(' ',a.grantor::regrole,a.is_grantable)
 FROM objects CROSS JOIN LATERAL aclexplode(acl) a WHERE a.grantee<>owner
 UNION ALL SELECT 'policy '||schemaname||'.'||tablename||'.'||policyname,concat_ws('|',roles,cmd,permissive,qual,with_check)
 FROM pg_policies WHERE schemaname IN ('public','dem','skadia_task','skadia_account')
 UNION ALL SELECT 'purpose '||task||' '||rel,to_jsonb(p)::text FROM skadia_rules.purpose p
 UNION ALL SELECT 'routine '||signature,callers::text FROM skadia_rules.routine`)
}

func checkStartupGrants(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	start := slices.IndexFunc(all, func(m embeddedMigration) bool { return strings.HasSuffix(m.name, "_account_hrv_read.up.sql") })
	end := slices.IndexFunc(all, func(m embeddedMigration) bool { return strings.HasSuffix(m.name, "_stream_compression_steps.up.sql") })
	if start < 1 || end < start {
		t.Fatal("missing startup migrations")
	}
	version, err := CurrentVersion(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all[:start] {
		if m.version > version {
			if err := applyPendingMigration(ctx, pool, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	install := func() {
		t.Helper()
		if err := registerIntermediateTables(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	install()
	before := startupGrants(t, pool)
	rules := ruleSnapshot(t, pool)
	for _, m := range all[start : end+1] {
		if err := applyPendingMigration(ctx, pool, m); err != nil {
			t.Fatal(err)
		}
		install()
	}
	after := startupGrants(t, pool)
	expected := maps.Clone(before)
	roles := textRows(t, pool, "SELECT id, dbrole::text FROM skadia_rules.identities")
	// Read the account's own daily HRV through the invoker routine.
	const hrv = "health_hrv_days(uuid,date,date,text,timestamp with time zone)"
	// Change stream layout and scheduling in separate transactions.
	const configure = "skadia_task.configure_activity_streams(text)"
	var owner string
	if err := pool.QueryRow(ctx, "SELECT current_user").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	expected["owner function "+configure] = owner
	expected["routine "+configure] = "{admin}"
	expected["routine public.health_hrv_days(uuid,date,date,text,timestamptz)"] = "{account,tool_rw,tool_ro}"
	for _, id := range []string{"account", "tool_ro", "tool_rw"} {
		expected["function "+hrv+" "+roles[id]+" EXECUTE"] = owner + " f"
	}
	expected["function "+configure+" "+roles["admin"]+" EXECUTE"] = owner + " f"
	// Find accounts due for seeding or eligible for an input watcher.
	key := "purpose upkeep users"
	expected[key] = strings.Replace(before[key], "is_active)", "is_active,system_artifacts_version,hotfolder_enabled)", 1)
	for _, col := range []string{"system_artifacts_version", "hotfolder_enabled"} {
		expected["column users."+col+" "+roles["upkeep"]+" SELECT"] = owner + " f"
	}
	// Storage sampling skips accounts whose files can disappear during cleanup.
	key = "purpose admin users"
	expected[key] = strings.Replace(before[key], "pending_email,must_change_password)", "pending_email,must_change_password,purge_started_at)", 1)
	expected["column users.purge_started_at "+roles["admin"]+" SELECT"] = owner + " f"
	// Match offline map probes to registered workers without exposing other worker columns.
	expected["purpose maps task_workers"] = `{"rel": "task_workers", "task": "maps", "locks": false, "rights": "SELECT (worker_id)", "rows_only": null}`
	expected["column task_workers.worker_id "+roles["maps"]+" SELECT"] = owner + " f"
	requireSame(t, "upgrade", after, expected)
	for id, role := range roles {
		var canRead, canConfigure, seed, watch, purge bool
		if err := pool.QueryRow(ctx, `SELECT has_function_privilege($1,$2,'EXECUTE'),has_function_privilege($1,$3,'EXECUTE'),
 has_column_privilege($1,'users','system_artifacts_version','SELECT'),has_column_privilege($1,'users','hotfolder_enabled','SELECT'),has_column_privilege($1,'users','purge_started_at','SELECT')`, role, hrv, configure).Scan(&canRead, &canConfigure, &seed, &watch, &purge); err != nil {
			t.Fatal(err)
		}
		if canRead != (id == "account" || id == "tool_ro" || id == "tool_rw") || canConfigure != (id == "admin") || (id == "upkeep" && (!seed || !watch)) || (id == "admin" && !purge) {
			t.Errorf("unexpected effective privileges for %s", id)
		}
	}
	for _, m := range slices.Backward(all[start : end+1]) {
		down, err := os.ReadFile(filepath.Join("migrations", strings.TrimSuffix(m.name, ".up.sql")+".down.sql"))
		if err != nil {
			t.Fatal(err)
		}
		execRuleSQL(t, pool, string(down))
	}
	requireSame(t, "rollback before installation", startupGrants(t, pool), before)
	execRuleSQL(t, pool, "UPDATE schema_migrations SET version=$1", all[start-1].version)
	install()
	requireSame(t, "rollback", startupGrants(t, pool), before)
	if !slices.Equal(ruleSnapshot(t, pool), rules) {
		t.Error("account rules changed after rollback")
	}
}

func TestMigration_AccountStartup_Grants(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	checkStartupGrants(t, pool)
}
