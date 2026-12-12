package migrations_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	chatWriteTrustUpFile   = "000425_chat_write_trust.up.sql"
	chatWriteTrustDownFile = "000425_chat_write_trust.down.sql"
)

func readChatWriteTrustSQL(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(body)
}

func TestMigration_ChatWriteTrustSQLDefinesRLS(t *testing.T) {
	sql := readChatWriteTrustSQL(t, chatWriteTrustUpFile)
	for _, want := range []string{
		"CREATE TABLE chat_write_trust",
		"REFERENCES users(id) ON DELETE CASCADE",
		"PRIMARY KEY (user_id, identity_hash)",
		"CHECK (level IN ('auto_single', 'auto_all'))",
		"ALTER TABLE chat_write_trust ENABLE ROW LEVEL SECURITY",
		"ALTER TABLE chat_write_trust FORCE ROW LEVEL SECURITY",
		"GRANT SELECT ON chat_write_trust TO skadia_readonly",
		"current_setting('app.current_user_id', true)",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("up migration missing %q", want)
		}
	}
	down := readChatWriteTrustSQL(t, chatWriteTrustDownFile)
	for _, want := range []string{
		"DROP TABLE IF EXISTS chat_write_trust",
		"DROP COLUMN IF EXISTS auto_confirm_identity",
		"DROP COLUMN IF EXISTS foreign_content_seen_at",
		"DROP COLUMN IF EXISTS confirmation_source",
		"DROP CONSTRAINT IF EXISTS agent_confirmations_source_check",
	} {
		if !strings.Contains(down, want) {
			t.Fatalf("down migration missing %q", want)
		}
	}
}

func chatWriteTrustHash(seed string) string {
	return strings.Repeat(seed, 64/len(seed))
}

func insertChatWriteTrustUser(t *testing.T, ctx context.Context, tx pgx.Tx, prefix string) string {
	t.Helper()
	id := uuid.NewString()
	name := prefix + "_" + id[:8]
	if _, err := tx.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')
	`, id, name, name+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	return id
}

func TestMigration_ChatWriteTrustSchema(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	var forceRLS, rls bool
	if err := pool.QueryRow(ctx, `
		SELECT relrowsecurity, relforcerowsecurity
		FROM pg_class
		WHERE relname = 'chat_write_trust' AND relnamespace = 'public'::regnamespace
	`).Scan(&rls, &forceRLS); err != nil {
		t.Fatalf("query chat_write_trust RLS flags: %v", err)
	}
	if !rls || !forceRLS {
		t.Fatalf("chat_write_trust RLS enabled=%v forced=%v, want both", rls, forceRLS)
	}

	var policies int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM pg_policies
		WHERE tablename = 'chat_write_trust' AND policyname IN ('cwt_read', 'cwt_rw')
	`).Scan(&policies); err != nil {
		t.Fatalf("query policies: %v", err)
	}
	if policies != 2 {
		t.Fatalf("chat_write_trust policy count = %d, want 2", policies)
	}

	var deleteRule string
	if err := pool.QueryRow(ctx, `
		SELECT rc.delete_rule
		FROM information_schema.referential_constraints rc
		JOIN information_schema.table_constraints tc
		  ON tc.constraint_name = rc.constraint_name AND tc.table_schema = rc.constraint_schema
		WHERE tc.table_schema = 'public' AND tc.table_name = 'chat_write_trust'
		  AND tc.constraint_type = 'FOREIGN KEY'
	`).Scan(&deleteRule); err != nil {
		t.Fatalf("query user FK: %v", err)
	}
	if deleteRule != "CASCADE" {
		t.Fatalf("chat_write_trust user FK delete rule = %q, want CASCADE", deleteRule)
	}

	for _, col := range []struct{ table, column, dataType string }{
		{"chat_sessions", "auto_confirm_identity", "text"},
		{"chat_sessions", "foreign_content_seen_at", "timestamp with time zone"},
		{"agent_audit_log", "confirmation_source", "text"},
	} {
		var dataType, nullable string
		if err := pool.QueryRow(ctx, `
			SELECT data_type, is_nullable FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2
		`, col.table, col.column).Scan(&dataType, &nullable); err != nil {
			t.Fatalf("%s.%s missing: %v", col.table, col.column, err)
		}
		if dataType != col.dataType || nullable != "YES" {
			t.Fatalf("%s.%s = (%s, nullable=%s), want (%s, YES)", col.table, col.column, dataType, nullable, col.dataType)
		}
	}
}

func TestMigration_ChatWriteTrustConstraintsAndCascade(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })

	userID := insertChatWriteTrustUser(t, ctx, tx, "cwt_constraints")
	exec := func(sql string, args ...any) error {
		if _, err := tx.Exec(ctx, "SAVEPOINT sp"); err != nil {
			t.Fatalf("savepoint: %v", err)
		}
		_, execErr := tx.Exec(ctx, sql, args...)
		if execErr != nil {
			if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT sp"); err != nil {
				t.Fatalf("rollback to savepoint: %v", err)
			}
			return execErr
		}
		if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT sp"); err != nil {
			t.Fatalf("release savepoint: %v", err)
		}
		return nil
	}
	insertTrust := `INSERT INTO chat_write_trust (user_id, identity_hash, model_label, level) VALUES ($1, $2, $3, $4)`

	for _, level := range []string{"auto_single", "auto_all"} {
		hash := chatWriteTrustHash(map[string]string{"auto_single": "a", "auto_all": "b"}[level])
		if err := exec(insertTrust, userID, hash, "sample-model", level); err != nil {
			t.Fatalf("insert level %s: %v", level, err)
		}
	}
	rejects := []struct {
		name  string
		hash  string
		label string
		level string
	}{
		{"level ask is not stored", chatWriteTrustHash("c"), "sample-model", "ask"},
		{"unknown level", chatWriteTrustHash("d"), "sample-model", "always"},
		{"uppercase hash", strings.ToUpper(chatWriteTrustHash("e")), "sample-model", "auto_all"},
		{"short hash", "abc123", "sample-model", "auto_all"},
		{"empty label", chatWriteTrustHash("f"), "", "auto_all"},
		{"long label", chatWriteTrustHash("1"), strings.Repeat("m", 201), "auto_all"},
		{"duplicate key", chatWriteTrustHash("a"), "sample-model", "auto_all"},
	}
	for _, rc := range rejects {
		if err := exec(insertTrust, userID, rc.hash, rc.label, rc.level); err == nil {
			t.Errorf("%s: insert succeeded, want constraint error", rc.name)
		}
	}

	var sessionID string
	if err := tx.QueryRow(ctx, `INSERT INTO chat_sessions (user_id) VALUES ($1) RETURNING id::text`, userID).Scan(&sessionID); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	if err := exec(`UPDATE chat_sessions SET auto_confirm_identity = $2, foreign_content_seen_at = now() WHERE id = $1`, sessionID, chatWriteTrustHash("a")); err != nil {
		t.Fatalf("set session trust state: %v", err)
	}
	if err := exec(`UPDATE chat_sessions SET auto_confirm_identity = 'not-a-hash' WHERE id = $1`, sessionID); err == nil {
		t.Error("chat_sessions accepted an invalid auto_confirm_identity")
	}

	for _, source := range []string{"user", "declined", "cancelled", "timeout", "auto_single", "auto_all", "auto_session"} {
		if err := exec(`
			INSERT INTO agent_confirmations (session_id, tool_call_id, user_id, tool_name, source, expires_at)
			VALUES ($1, $2, $3, 'rename_activity', $4, now() + interval '5 minutes')
		`, sessionID, "call-"+source, userID, source); err != nil {
			t.Errorf("agent_confirmations rejected source %q: %v", source, err)
		}
		if err := exec(`
			INSERT INTO agent_audit_log (user_id, session_id, tool_call_id, tool_name, args, result_status, confirmation_source)
			VALUES ($1, $2, $3, 'rename_activity', '{}'::jsonb, 'pending', $4)
		`, userID, sessionID, "audit-"+source, source); err != nil {
			t.Errorf("agent_audit_log rejected confirmation_source %q: %v", source, err)
		}
	}
	if err := exec(`
		INSERT INTO agent_confirmations (session_id, tool_call_id, user_id, tool_name, source, expires_at)
		VALUES ($1, 'call-bogus', $2, 'rename_activity', 'auto_everything', now() + interval '5 minutes')
	`, sessionID, userID); err == nil {
		t.Error("agent_confirmations accepted an unknown source")
	}
	if err := exec(`
		INSERT INTO agent_audit_log (user_id, session_id, tool_call_id, tool_name, args, result_status, confirmation_source)
		VALUES ($1, $2, 'audit-bogus', 'rename_activity', '{}'::jsonb, 'pending', 'auto_everything')
	`, userID, sessionID); err == nil {
		t.Error("agent_audit_log accepted an unknown confirmation_source")
	}

	if err := exec(`DELETE FROM users WHERE id = $1`, userID); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	var left int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM chat_write_trust WHERE user_id = $1`, userID).Scan(&left); err != nil {
		t.Fatalf("count after delete: %v", err)
	}
	if left != 0 {
		t.Fatalf("chat_write_trust rows after user delete = %d, want 0", left)
	}
}

func TestMigration_ChatWriteTrustRLSIsolatesUsers(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })

	userA := insertChatWriteTrustUser(t, ctx, tx, "cwt_rls_a")
	userB := insertChatWriteTrustUser(t, ctx, tx, "cwt_rls_b")
	for _, row := range []struct{ user, hash string }{
		{userA, chatWriteTrustHash("a")},
		{userA, chatWriteTrustHash("b")},
		{userB, chatWriteTrustHash("a")},
	} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO chat_write_trust (user_id, identity_hash, model_label, level)
			VALUES ($1, $2, 'sample-model', 'auto_single')
		`, row.user, row.hash); err != nil {
			t.Fatalf("insert trust row: %v", err)
		}
	}

	countAsReadonly := func(userID string) int {
		t.Helper()
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
			t.Fatalf("set app.current_user_id: %v", err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('role', public.skadia_db_role('skadia_readonly'), true)`); err != nil {
			t.Fatalf("set role: %v", err)
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM chat_write_trust`).Scan(&n); err != nil {
			t.Fatalf("count visible rows: %v", err)
		}
		if _, err := tx.Exec(ctx, `RESET ROLE`); err != nil {
			t.Fatalf("reset role: %v", err)
		}
		return n
	}
	if n := countAsReadonly(uuid.NewString()); n != 0 {
		t.Errorf("unknown user sees %d rows, want 0", n)
	}
	if n := countAsReadonly(userA); n != 2 {
		t.Errorf("user A sees %d rows, want 2", n)
	}
	if n := countAsReadonly(userB); n != 1 {
		t.Errorf("user B sees %d rows, want 1", n)
	}

	var canWrite bool
	if err := tx.QueryRow(ctx, `SELECT has_table_privilege(public.skadia_db_role('skadia_readonly'), 'public.chat_write_trust', 'INSERT')`).Scan(&canWrite); err != nil {
		t.Fatalf("check readonly insert privilege: %v", err)
	}
	if canWrite {
		t.Fatal("skadia_readonly must not be able to write chat_write_trust")
	}
	var sqlAgentCanRead bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = public.skadia_db_role('skadia_sql_agent'))
		   AND has_table_privilege(public.skadia_db_role('skadia_sql_agent'), 'public.chat_write_trust', 'SELECT')
	`).Scan(&sqlAgentCanRead); err != nil {
		t.Fatalf("check sql agent privilege: %v", err)
	}
	if sqlAgentCanRead {
		t.Fatal("the SQL agent role must not read chat_write_trust")
	}
}

func TestMigration_ChatWriteTrustDownAndUpRoundTrip(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })

	if _, err := tx.Exec(ctx, readChatWriteTrustSQL(t, chatWriteTrustDownFile)); err != nil {
		t.Fatalf("apply down migration: %v", err)
	}
	var tableExists bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('public.chat_write_trust') IS NOT NULL`).Scan(&tableExists); err != nil {
		t.Fatalf("check table after down: %v", err)
	}
	if tableExists {
		t.Fatal("chat_write_trust still exists after down migration")
	}
	var leftover int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'public'
		  AND ((table_name = 'chat_sessions' AND column_name IN ('auto_confirm_identity', 'foreign_content_seen_at'))
		    OR (table_name = 'agent_audit_log' AND column_name = 'confirmation_source'))
	`).Scan(&leftover); err != nil {
		t.Fatalf("check columns after down: %v", err)
	}
	if leftover != 0 {
		t.Fatalf("%d added columns remain after down migration", leftover)
	}
	var sourceCheck bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'agent_confirmations_source_check')
	`).Scan(&sourceCheck); err != nil {
		t.Fatalf("check constraint after down: %v", err)
	}
	if sourceCheck {
		t.Fatal("agent_confirmations_source_check remains after down migration")
	}

	if _, err := tx.Exec(ctx, readChatWriteTrustSQL(t, chatWriteTrustUpFile)); err != nil {
		t.Fatalf("re-apply up migration: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT to_regclass('public.chat_write_trust') IS NOT NULL`).Scan(&tableExists); err != nil {
		t.Fatalf("check table after up: %v", err)
	}
	if !tableExists {
		t.Fatal("chat_write_trust missing after re-applying up migration")
	}
}
