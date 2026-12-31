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

func checkGrantRange(t *testing.T, pool *pgxpool.Pool, first, last string, verify func(before, expected, after, roles map[string]string, owner string)) {
	t.Helper()
	ctx := t.Context()
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	start := slices.IndexFunc(all, func(m embeddedMigration) bool { return strings.HasSuffix(m.name, first) })
	end := slices.IndexFunc(all, func(m embeddedMigration) bool { return strings.HasSuffix(m.name, last) })
	if start < 1 || end < start {
		t.Fatal("missing migrations")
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
	modifierSync := func() map[string]string {
		return textRows(t, pool, "SELECT proname,pg_get_functiondef(oid) FROM pg_proc WHERE oid='public.skadia_resync_system_modifier_tags(uuid[])'::regprocedure")
	}
	definition := modifierSync()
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
	var owner string
	if err := pool.QueryRow(ctx, "SELECT current_user").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	verify(before, expected, after, roles, owner)
	for _, m := range slices.Backward(all[start : end+1]) {
		down, err := os.ReadFile(filepath.Join("migrations", strings.TrimSuffix(m.name, ".up.sql")+".down.sql"))
		if err != nil {
			t.Fatal(err)
		}
		execRuleSQL(t, pool, string(down))
	}
	requireSame(t, "modifier sync after rollback", modifierSync(), definition)
	requireSame(t, "rollback before installation", startupGrants(t, pool), before)
	execRuleSQL(t, pool, "UPDATE schema_migrations SET version=$1", all[start-1].version)
	install()
	requireSame(t, "rollback", startupGrants(t, pool), before)
	if !slices.Equal(ruleSnapshot(t, pool), rules) {
		t.Error("account rules changed after rollback")
	}
	for _, m := range all[start : end+1] {
		if err := applyPendingMigration(ctx, pool, m); err != nil {
			t.Fatal(err)
		}
		install()
	}
	requireSame(t, "upgrade after rollback", startupGrants(t, pool), after)
}

func checkStartupGrants(t *testing.T, pool *pgxpool.Pool) {
	ctx := t.Context()
	checkGrantRange(t, pool, "_account_hrv_read.up.sql", "_stream_compression_steps.up.sql", func(before, expected, after, roles map[string]string, owner string) {
		// Read the account's own daily HRV through the invoker routine.
		const hrv = "health_hrv_days(uuid,date,date,text,timestamp with time zone)"
		// Change stream layout and scheduling in separate transactions.
		const configure = "skadia_task.configure_activity_streams(text)"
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
	})
}

func checkRouteGrants(t *testing.T, pool *pgxpool.Pool) {
	checkGrantRange(t, pool, "_account_management.up.sql", "_governance_projection.up.sql", func(before, expected, after, roles map[string]string, owner string) {
		var request string
		if err := pool.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_request')").Scan(&request); err != nil {
			t.Fatal(err)
		}
		// Read names and account state for visibility, ranking and maintenance.
		for _, role := range []string{request, roles["admin"], roles["compare"], roles["upkeep"], roles["removal"]} {
			expected["relation skadia_accounts "+role+" SELECT"] = owner + " f"
		}
		for key, value := range before {
			if strings.Contains(key, "function skadia_rules.account_rights(") {
				expected[strings.Replace(key, "account_rights(", "account_table_rights(", 1)] = value
			}
		}
		// Manage account mail, folder allocation, and pending addresses on password reset.
		key := "purpose admin users"
		expected[key] = strings.NewReplacer("purge_started_at)", "purge_started_at,hotfolder_enabled,locale,library_dir_name)", "password_changed_at)", "password_changed_at,pending_email,hotfolder_enabled,library_dir_name)").Replace(before[key])
		for op, cols := range map[string][]string{"SELECT": {"hotfolder_enabled", "locale", "library_dir_name"}, "UPDATE": {"pending_email", "hotfolder_enabled", "library_dir_name"}} {
			for _, col := range cols {
				expected["column users."+col+" "+roles["admin"]+" "+op] = owner + " f"
			}
		}
		// Only the account may finish deletion. Both account and removal rebuild rights.
		for signature, callers := range map[string][]string{"skadia_finish_account_deletion()": {"account"}, "skadia_refresh_target_rights(text[],uuid[])": {"account", "removal"}} {
			expected["owner function "+signature] = owner
			expected["routine public."+signature] = "{" + strings.Join(callers, ",") + "}"
			for _, id := range callers {
				expected["function "+signature+" "+roles[id]+" EXECUTE"] = owner + " f"
			}
			for id, role := range roles {
				var got bool
				if err := pool.QueryRow(t.Context(), "SELECT has_function_privilege($1,$2,'EXECUTE')", role, signature).Scan(&got); err != nil || got != slices.Contains(callers, id) {
					t.Errorf("%s %s: %t %v", id, signature, got, err)
				}
			}
		}
		requireSame(t, "route grants", after, expected)
	})
}

func TestMigration_AccountRoutes_Grants(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	checkRouteGrants(t, pool)
}

func TestMigration_AccountStartup_Grants(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	checkStartupGrants(t, pool)
}

func TestMigration_WorkerSessions_Grants(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	checkGrantRange(t, pool, "_worker_sessions.up.sql", "_map_workers.up.sql", func(before, expected, after, roles map[string]string, owner string) {
		for signature, caller := range map[string]string{
			"skadia_writer_gone(text,inet)": "jobs", "skadia_reap_worker_sessions(double precision)": "jobs",
			"skadia_document_source(uuid)": "jobs", "skadia_analyze_imports()": "upkeep",
		} {
			expected["owner function "+signature] = owner
			expected["routine public."+signature] = "{" + caller + "}"
			expected["function "+signature+" "+roles[caller]+" EXECUTE"] = owner + " f"
			for id, role := range roles {
				var got bool
				if err := pool.QueryRow(t.Context(), "SELECT has_function_privilege($1,$2,'EXECUTE')", role, signature).Scan(&got); err != nil || got != (id == caller) {
					t.Errorf("%s %s: %t %v", id, signature, got, err)
				}
			}
		}
		// Selection may see login time, queue ownership and scheduling state.
		role := roles["upkeep"]
		expected["purpose upkeep users"] = strings.Replace(before["purpose upkeep users"], "hotfolder_enabled)", "hotfolder_enabled,last_login_at,purge_started_at)", 1)
		expected["column users.purge_started_at "+role+" SELECT"] = owner + " f"
		expected["column users.last_login_at "+role+" SELECT"] = owner + " f"
		for rel, cols := range map[string]string{"recording_groups": "id,user_id,sport_retry_at", "recording_group_members": "group_id,sport_sync", "activity_sport_changes": "activity_id,retry_at"} {
			expected["purpose upkeep "+rel] = `{"rel": "` + rel + `", "task": "upkeep", "locks": false, "rights": "SELECT (` + cols + `)", "rows_only": null}`
			for col := range strings.SplitSeq(cols, ",") {
				expected["column "+rel+"."+col+" "+role+" SELECT"] = owner + " f"
			}
			expected["policy public."+rel+".sk_rule_upkeep"] = "{" + role + "}|ALL|PERMISSIVE|true|true"
		}
		// Deletion retries use the last start even after job retention expires.
		expected["purpose removal auth_audit_log"] = `{"rel": "auth_audit_log", "task": "removal", "locks": false, "rights": "SELECT (user_id,event_type,created_at)", "rows_only": "event_type = 'gdpr_purge_started'"}`
		for _, col := range []string{"user_id", "event_type", "created_at"} {
			expected["column auth_audit_log."+col+" "+roles["removal"]+" SELECT"] = owner + " f"
		}
		const started = "(event_type = 'gdpr_purge_started'::text)"
		expected["policy public.auth_audit_log.sk_rule_removal"] = "{" + roles["removal"] + "}|ALL|PERMISSIVE|" + started + "|" + started
		key := "purpose maps task_workers"
		expected[key] = strings.Replace(before[key], "worker_id)", "worker_id,heartbeat_at,runs_tasks,volumes)", 1)
		for _, col := range []string{"heartbeat_at", "runs_tasks", "volumes"} {
			expected["column task_workers."+col+" "+roles["maps"]+" SELECT"] = owner + " f"
		}
		requireSame(t, "worker grants", after, expected)
	})
}

func TestMigration_GeodataAdministration_Grants(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	checkGrantRange(t, pool, "_geodata_administration.up.sql", "_geodata_administration.up.sql", func(_, expected, after, roles map[string]string, owner string) {
		role := roles["admin"]
		// The administration reads the areas, their files and the requests, and
		// creates whole areas. On existing areas it writes only the columns of a
		// request or a decision, not what a run records. It deletes nothing.
		for rel, columns := range map[string]struct{ insert, update string }{
			"geo_areas": {"*", "label,features,categories,auto_update,desired_rev,refresh_requested_at,requested_ops," +
				"manual_requested_at,manual_ignore_disk,last_error,next_attempt_at,offline_max_zoom,offline_refresh_requested_at,updated_at"},
			"geo_sources":       {"id,pbf_url,state", "size_bytes,size_checked_at,updated_at"},
			"geo_artifacts":     {"", "cleanup_requested_at,updated_at"},
			"geo_offline_state": {"move_requested_at,legacy_replace_confirmed_at", "move_requested_at,legacy_replace_confirmed_at,updated_at"},
			"geo_offline_cells": {"", "error,next_attempt_at,updated_at"},
			"geo_area_requests": {"", "status,decided_by,decided_at,decision_note,area_id"},
		} {
			rights := "SELECT"
			expected["relation "+rel+" "+role+" SELECT"] = owner + " f"
			for _, op := range []struct{ name, columns string }{{"INSERT", columns.insert}, {"UPDATE", columns.update}} {
				switch op.columns {
				case "":
				case "*":
					rights += ", " + op.name
					expected["relation "+rel+" "+role+" "+op.name] = owner + " f"
				default:
					rights += ", " + op.name + " (" + op.columns + ")"
					for col := range strings.SplitSeq(op.columns, ",") {
						expected["column "+rel+"."+col+" "+role+" "+op.name] = owner + " f"
					}
				}
			}
			expected["purpose admin "+rel] = `{"rel": "` + rel + `", "task": "admin", "locks": false, "rights": "` + rights + `", "rows_only": null}`
		}
		// Only the requests have an owner.
		expected["policy public.geo_area_requests.sk_rule_admin"] = "{" + role + "}|ALL|PERMISSIVE|true|true"
		requireSame(t, "upgrade", after, expected)
	})
}

func TestMigration_DatabaseSize_Grants(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	checkGrantRange(t, pool, "_database_size.up.sql", "_database_size.up.sql", func(_, expected, after, roles map[string]string, owner string) {
		const size = "skadia_task.database_size()"
		expected["owner function "+size] = owner
		expected["routine "+size] = "{jobs,maps}"
		for _, purpose := range []string{"jobs", "maps"} {
			expected["function "+size+" "+roles[purpose]+" EXECUTE"] = owner + " f"
		}
		requireSame(t, "upgrade", after, expected)
	})
}
