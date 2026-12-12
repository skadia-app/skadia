package migrations_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestMigration_ChatPersistenceAndReplicaCoordination_SchemaAndRoundTrip(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	// 1. Verify chat_messages columns exist with expected types/defaults.
	var metaType string
	if err := pool.QueryRow(ctx, `
		SELECT data_type FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'chat_messages' AND column_name = 'metadata'
	`).Scan(&metaType); err != nil {
		t.Fatalf("chat_messages.metadata column missing: %v", err)
	}
	if metaType != "jsonb" {
		t.Fatalf("chat_messages.metadata data_type = %q, want jsonb", metaType)
	}

	var isErrType, isErrDefault, isErrNullable string
	if err := pool.QueryRow(ctx, `
		SELECT data_type, column_default, is_nullable FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'chat_messages' AND column_name = 'is_error'
	`).Scan(&isErrType, &isErrDefault, &isErrNullable); err != nil {
		t.Fatalf("chat_messages.is_error column missing: %v", err)
	}
	if isErrType != "boolean" || isErrNullable != "NO" {
		t.Fatalf("chat_messages.is_error = (%q, nullable=%q, default=%q), want boolean NOT NULL", isErrType, isErrNullable, isErrDefault)
	}

	// 2. Verify RLS enabled and no grants for skadia_readonly or skadia_sql_agent.
	for _, tbl := range []string{"agent_confirmations", "agent_rate_limits"} {
		var rlsEnabled bool
		if err := pool.QueryRow(ctx, `
			SELECT c.relrowsecurity FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = 'public' AND c.relname = $1
		`, tbl).Scan(&rlsEnabled); err != nil {
			t.Fatalf("query relrowsecurity for %s: %v", tbl, err)
		}
		if !rlsEnabled {
			t.Fatalf("%s must have ROW LEVEL SECURITY enabled", tbl)
		}
		for _, role := range []string{"skadia_readonly", "skadia_sql_agent"} {
			var hasPriv bool
			if err := pool.QueryRow(ctx, `SELECT has_table_privilege(public.skadia_db_role($1), $2, 'SELECT')`, role, "public."+tbl).Scan(&hasPriv); err != nil {
				t.Fatalf("check %s privilege on %s: %v", role, tbl, err)
			}
			if hasPriv {
				t.Fatalf("role %s must NOT have SELECT privilege on %s", role, tbl)
			}
		}
	}

	// 3. Verify constraints & CASCADE deletion inside a rolled-back transaction.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx)

	userID := uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO users (id, username, email, password_hash)
		VALUES ($1, $2, $3, 'hash')
	`, userID, "mig-"+userID.String()[:8], "mig-"+userID.String()[:8]+"@example.test"); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	// agent_confirmations works without a chat_sessions row and enforces CHECK constraints.
	sessionID := uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO agent_confirmations (session_id, tool_call_id, user_id, action_id, kind, tool_name, args, summary, expires_at, consumed_at)
		VALUES ($1, 'tc-1', $2, 'act-1', 'external_read', 'query_weather_at_point_time', '{"lat":47.0}'::jsonb, 'Fetch weather', $3, NULL)
	`, sessionID, userID, time.Now().Add(5*time.Minute)); err != nil {
		t.Fatalf("insert valid agent_confirmations: %v", err)
	}
	if _, err := tx.Exec(ctx, `SAVEPOINT bad_kind`); err != nil {
		t.Fatalf("create savepoint: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO agent_confirmations (session_id, tool_call_id, user_id, kind, tool_name, expires_at)
		VALUES ($1, 'tc-bad', $2, 'invalid_kind', 'tool', $3)
	`, sessionID, userID, time.Now().Add(time.Minute)); err == nil {
		t.Fatal("expected CHECK violation for invalid kind")
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT bad_kind`); err != nil {
		t.Fatalf("rollback savepoint: %v", err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO agent_rate_limits (user_id, bucket_key, window_start, count, expires_at)
		VALUES ($1, 'chat:send', date_trunc('minute', now()), 1, now() + interval '1 minute')
	`, userID); err != nil {
		t.Fatalf("insert agent_rate_limits: %v", err)
	}

	// Deleting the user must CASCADE both tables.
	if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	var confirmCount, rlCount int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_confirmations WHERE user_id = $1`, userID).Scan(&confirmCount); err != nil {
		t.Fatalf("count agent_confirmations: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_rate_limits WHERE user_id = $1`, userID).Scan(&rlCount); err != nil {
		t.Fatalf("count agent_rate_limits: %v", err)
	}
	if confirmCount != 0 || rlCount != 0 {
		t.Fatalf("expected CASCADE delete, got confirm=%d rl=%d", confirmCount, rlCount)
	}
	_ = tx.Rollback(ctx)

	// 4. Verify .down.sql -> .up.sql round-trip inside a rolled-back transaction.
	downSQL := readMigrationFileBySuffix(t, "_chat_persistence_and_replica_coordination.down.sql")
	upSQL := readMigrationFileBySuffix(t, "_chat_persistence_and_replica_coordination.up.sql")

	rtTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin roundtrip tx: %v", err)
	}
	defer rtTx.Rollback(ctx)

	if _, err := rtTx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("exec down migration: %v", err)
	}
	var tblExists bool
	if err := rtTx.QueryRow(ctx, `SELECT to_regclass('public.agent_confirmations') IS NOT NULL OR to_regclass('public.agent_rate_limits') IS NOT NULL`).Scan(&tblExists); err != nil {
		t.Fatalf("check tables dropped: %v", err)
	}
	if tblExists {
		t.Fatal("coordination tables still exist after down migration")
	}
	if _, err := rtTx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("re-exec up migration: %v", err)
	}
	if err := rtTx.QueryRow(ctx, `SELECT to_regclass('public.agent_confirmations') IS NOT NULL AND to_regclass('public.agent_rate_limits') IS NOT NULL`).Scan(&tblExists); err != nil {
		t.Fatalf("check tables recreated: %v", err)
	}
	if !tblExists {
		t.Fatal("coordination tables missing after re-applying up migration")
	}
}
