package migrations_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestMigration_AutomationRuleSchema_OwnerRoundTrip(t *testing.T) {
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// Restore the trigger dependencies and ownership of the historical schema.
	if _, err := tx.Exec(ctx, readMigrationSQL(t, "*_workshop_revisions.down.sql")); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("exec: %v", err)
		}
	}
	check := func(sql string, args ...any) {
		t.Helper()
		var ok bool
		if err := tx.QueryRow(ctx, sql, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("check failed: %s (%v)", sql, err)
		}
	}
	up := readMigrationSQL(t, "*_automation_rule_revisions_and_job_guard.up.sql")
	down := readMigrationSQL(t, "*_automation_rule_revisions_and_job_guard.down.sql")
	exec(down)

	// Use a transaction-local test owner so FORCE RLS on automation_rules
	// applies to the migration itself. Membership tables must stay writable.
	owner := "rule_owner_" + uuid.NewString()[:8]
	exec("CREATE ROLE " + owner + " NOLOGIN NOSUPERUSER NOBYPASSRLS")
	exec("GRANT EXECUTE ON FUNCTION pg_catalog.set_config(text, text, boolean) TO " + owner)
	exec("GRANT ALL ON SCHEMA public TO " + owner)
	exec("GRANT SELECT ON task_workers TO " + owner)
	for _, table := range []string{"users", "activities", "recording_groups", "recording_group_members",
		"activity_fusion_memberships", "background_jobs", "automation_rules"} {
		exec("ALTER TABLE " + table + " OWNER TO " + owner)
	}
	a, b := uuid.NewString(), uuid.NewString()
	group, merged, other, source := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	addUser := func(uid string) {
		t.Helper()
		exec(`INSERT INTO users (id, username, email, password_hash) VALUES ($1, $2, $3, 'hash')`,
			uid, "rule_"+uid[:8], uid+"@example.test")
	}
	asUser := func(uid string) {
		t.Helper()
		exec(`SELECT set_config('app.current_user_id', $1, true)`, uid)
	}
	addUser(a)
	addUser(b)
	asUser(a)
	exec(`INSERT INTO activities (id, user_id, title, sport_type, started_at)
		VALUES ($1, $4, 'Merged', 'running', now()), ($2, $4, 'Other', 'running', now()),
		       ($3, $4, 'Source', 'running', now())`, merged, other, source, a)
	exec(`INSERT INTO recording_groups (id, user_id, primary_activity_id) VALUES ($1, $2, $3)`, group, a, merged)
	exec("SET LOCAL ROLE " + owner)
	insertRule := func(uid string) {
		t.Helper()
		asUser(uid)
		exec(`INSERT INTO automation_rules (user_id, name, conditions, actions, created_at)
			  VALUES ($1, 'Historical', '[]', '[]', now() - interval '1 year'),
			         ($1, 'Unknown', '[]', '[]', NULL)`, uid)
	}
	insertRule(a)
	insertRule(b)
	checkBackfill := func(uid string) {
		t.Helper()
		asUser(uid)
		check(`SELECT count(*) = 2 AND bool_and(version = 1 AND updated_at = coalesce(created_at, now()))
		       FROM automation_rules WHERE user_id = $1 AND name IN ('Historical', 'Unknown')`, uid)
	}
	checkAccess := func(enabled bool) {
		t.Helper()
		for _, table := range []string{"recording_group_members", "activity_fusion_memberships"} {
			check(`SELECT relrowsecurity = $2 AND NOT relforcerowsecurity
			        AND has_table_privilege(public.skadia_db_role('skadia_readonly'), oid, 'SELECT') = $2
			        AND NOT has_table_privilege(public.skadia_db_role('skadia_readonly'), oid, 'INSERT,UPDATE,DELETE')
			        AND NOT has_table_privilege(public.skadia_db_role('skadia_sql_agent'), oid, 'SELECT')
			        AND NOT has_table_privilege(public.skadia_db_role('skadia_tiles'), oid, 'SELECT')
			        FROM pg_class WHERE oid = $1::regclass`, table, enabled)
		}
	}

	asUser(a)
	exec(up)
	check(`SELECT current_setting('app.current_user_id') = $1`, a)
	checkBackfill(a)
	checkBackfill(b)
	checkAccess(true)

	asUser(a)
	exec(`INSERT INTO recording_group_members (group_id, activity_id) VALUES ($1, $2), ($1, $3), ($1, $4)`,
		group, merged, other, source)
	exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
		VALUES ($1, $2, 'gps', $3)`, merged, source, a)
	// Flush the deferred group trigger, including removal of the fusion source.
	exec("SET CONSTRAINTS ALL IMMEDIATE")
	check(`SELECT count(*) = 2 AND bool_and(activity_id <> $2)
	       FROM recording_group_members WHERE group_id = $1`, group, source)
	exec("RESET ROLE")
	exec(`SELECT set_config('role', public.skadia_db_role('skadia_readonly'), true)`)
	asUser(a)
	check(`SELECT count(*) = 2 FROM recording_group_members WHERE group_id = $1`, group)
	check(`SELECT count(*) = 1 FROM activity_fusion_memberships WHERE merged_id = $1`, merged)
	asUser(b)
	check(`SELECT count(*) = 0 FROM recording_group_members WHERE group_id = $1`, group)
	check(`SELECT count(*) = 0 FROM activity_fusion_memberships WHERE merged_id = $1`, merged)
	asUser("")
	check(`SELECT count(*) = 0 FROM activity_fusion_memberships`)
	// The existing activities policy can reject the empty UUID during
	// planning. In either case no membership may be returned.
	exec("SAVEPOINT empty_user")
	var count int
	err = tx.QueryRow(ctx, `SELECT count(*) FROM recording_group_members`).Scan(&count)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); count != 0 || (err != nil && (!ok || pgErr.Code != "22P02")) {
		t.Fatalf("group memberships without user: count=%d, err=%v", count, err)
	}
	exec("ROLLBACK TO empty_user")

	exec("RESET ROLE")
	c := uuid.NewString()
	addUser(c)
	exec("SET LOCAL ROLE " + owner)
	insertRule(c)
	check(`SELECT count(*) = 2 AND bool_and(version = 1 AND updated_at = now())
	       FROM automation_rules WHERE user_id = $1`, c)
	exec(down)
	checkAccess(false)
	check(`SELECT to_regclass('idx_bg_jobs_one_running_rule_apply') IS NULL AND NOT EXISTS (
		SELECT 1 FROM pg_attribute WHERE attrelid = 'automation_rules'::regclass
			AND attname IN ('version', 'updated_at') AND NOT attisdropped)`)
	asUser("")
	exec(up)
	check(`SELECT current_setting('app.current_user_id') = ''`)
	checkAccess(true)
	checkBackfill(a)
	checkBackfill(b)
	checkBackfill(c)
}

func TestMigration_AutomationRuleSchema_JobExclusion(t *testing.T) {
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	up := readMigrationSQL(t, "*_automation_rule_revisions_and_job_guard.up.sql")
	exec(readMigrationSQL(t, "*_automation_rule_revisions_and_job_guard.down.sql"))
	a, b, worker := uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO task_workers (worker_id, hostname, runs_tasks) VALUES ($1, 'worker', true)`, worker)
	exec(`SELECT set_config('skadia.worker_id', $1, true)`, worker)
	exec(`INSERT INTO background_jobs (user_id, job_type, started_at)
	      VALUES ($1, 'rule_apply', now() - interval '1 hour'), ($1, 'apply_rules', now())`, a)
	exec("SAVEPOINT both_live")
	_, err = tx.Exec(ctx, up)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "P0001" ||
		!strings.Contains(pgErr.Message, "Concurrent rule applications") {
		t.Fatalf("expected drain instruction for active jobs, got %v", err)
	}
	exec("ROLLBACK TO both_live")
	// The older job remains live for A. Neither job has a live owner for B.
	exec(`UPDATE background_jobs SET worker_id = $2 WHERE user_id = $1 AND job_type = 'apply_rules'`, a, uuid.NewString())
	exec(`SELECT set_config('skadia.worker_id', $1, true)`, uuid.NewString())
	exec(`INSERT INTO background_jobs (user_id, job_type, started_at)
	      VALUES ($1, 'rule_apply', now() - interval '1 hour'), ($1, 'apply_rules', now()),
	             ($1, 'activity_recompute', now())`, b)
	exec(up)
	for uid, survivor := range map[string]string{a: "rule_apply", b: "apply_rules"} {
		var running, interrupted int
		err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'running' AND job_type = $2),
			count(*) FILTER (WHERE job_type <> $2 AND status = 'failed' AND error = 'interrupted' AND finished_at IS NOT NULL)
			FROM background_jobs WHERE user_id = $1 AND job_type IN ('apply_rules', 'rule_apply')`,
			uid, survivor).Scan(&running, &interrupted)
		if err != nil || running != 1 || interrupted != 1 {
			t.Fatalf("%s survivor: running=%d, interrupted=%d, err=%v", survivor, running, interrupted, err)
		}
	}
	exec("SAVEPOINT conflict")
	_, err = tx.Exec(ctx, `INSERT INTO background_jobs (user_id, job_type) VALUES ($1, 'apply_rules')`, a)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23505" ||
		pgErr.ConstraintName != "idx_bg_jobs_one_running_rule_apply" {
		t.Fatalf("expected cross-job uniqueness conflict, got %v", err)
	}
	exec("ROLLBACK TO conflict")
	exec(`UPDATE background_jobs SET status = 'completed' WHERE user_id = $1 AND job_type = 'rule_apply'`, a)
	exec(`INSERT INTO background_jobs (user_id, job_type) VALUES ($1, 'apply_rules')`, a)
}
