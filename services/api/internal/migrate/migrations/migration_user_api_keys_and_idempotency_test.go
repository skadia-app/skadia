package migrations_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func migrationSQLFilesByTopic(t *testing.T, topic string) (upSQL, downSQL string) {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	dir := filepath.Dir(file)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var upPath, downPath string
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, "_"+topic+".up.sql") {
			upPath = filepath.Join(dir, name)
		}
		if strings.HasSuffix(name, "_"+topic+".down.sql") {
			downPath = filepath.Join(dir, name)
		}
	}
	if upPath == "" || downPath == "" {
		t.Fatalf("could not find up/down SQL files for topic %q", topic)
	}
	upBytes, err := os.ReadFile(upPath)
	if err != nil {
		t.Fatalf("read up sql: %v", err)
	}
	downBytes, err := os.ReadFile(downPath)
	if err != nil {
		t.Fatalf("read down sql: %v", err)
	}
	return string(upBytes), string(downBytes)
}

func TestMigration_UserAPIKeysAndIdempotency_SchemaAndConstraints(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	// Verify RLS is enabled and skadia_readonly has no SELECT privilege on either table.
	for _, table := range []string{"user_api_keys", "api_idempotency_keys"} {
		var rlsEnabled bool
		if err := pool.QueryRow(ctx, `
			SELECT relrowsecurity
			  FROM pg_class c
			  JOIN pg_namespace n ON n.oid = c.relnamespace
			 WHERE n.nspname = 'public' AND c.relname = $1`, table).Scan(&rlsEnabled); err != nil {
			t.Fatalf("query RLS for %s: %v", table, err)
		}
		if !rlsEnabled {
			t.Fatalf("expected RLS enabled on %s", table)
		}

		var roSelect bool
		if err := pool.QueryRow(ctx, `SELECT has_table_privilege(public.skadia_db_role('skadia_readonly'), $1, 'SELECT')`, table).Scan(&roSelect); err != nil {
			t.Fatalf("query readonly privilege for %s: %v", table, err)
		}
		if roSelect {
			t.Fatalf("skadia_readonly must NOT have SELECT privilege on %s", table)
		}
	}

	userID := uuid.NewString()
	_, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID,
		"mig_apikey_"+userID[:8],
		"mig_apikey_"+userID[:8]+"@example.com",
	)
	if err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DELETE FROM users WHERE id = $1", userID)
	})

	sum := func(s string) string {
		h := sha256.Sum256([]byte(s))
		return hex.EncodeToString(h[:])
	}

	// Valid user_api_keys insert succeeds.
	h1 := sum("ska_valid_key_1")
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes)
		VALUES ($1, 'Valid Key', 'ska_aaaaaaaa', $2, ARRAY['activities:upload'])`,
		userID, h1); err != nil {
		t.Fatalf("valid user_api_keys insert failed: %v", err)
	}

	// Duplicate key_hash rejected by UNIQUE constraint.
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes)
		VALUES ($1, 'Dup Hash', 'ska_aaaaaaaa', $2, ARRAY['activities:upload'])`,
		userID, h1); err == nil {
		t.Fatal("duplicate key_hash accepted, want unique violation")
	}

	// Untrimmed name rejected by CHECK constraint.
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes)
		VALUES ($1, ' padded ', 'ska_aaaaaaaa', $2, ARRAY['activities:upload'])`,
		userID, sum("ska_padded")); err == nil {
		t.Fatal("untrimmed name accepted, want check constraint failure")
	}

	// Empty scopes rejected by CHECK constraint.
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes)
		VALUES ($1, 'No Scopes', 'ska_aaaaaaaa', $2, ARRAY[]::TEXT[])`,
		userID, sum("ska_noscopes")); err == nil {
		t.Fatal("empty scopes accepted, want check constraint failure")
	}

	// admin:full without expires_at rejected by CHECK constraint.
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes, expires_at)
		VALUES ($1, 'Admin Full No Exp', 'ska_aaaaaaaa', $2, ARRAY['admin:full'], NULL)`,
		userID, sum("ska_adminfull_noexp")); err == nil {
		t.Fatal("admin:full without expires_at accepted, want check constraint failure")
	}

	// admin:full with expires_at > 90 days rejected by CHECK constraint.
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes, expires_at)
		VALUES ($1, 'Admin Full 91d', 'ska_aaaaaaaa', $2, ARRAY['admin:full'], $3)`,
		userID, sum("ska_adminfull_91d"), time.Now().Add(91*24*time.Hour)); err == nil {
		t.Fatal("admin:full with >90d expires_at accepted, want check constraint failure")
	}

	// admin:full with future expires_at <= 90 days succeeds.
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes, expires_at)
		VALUES ($1, 'Admin Full Exp', 'ska_aaaaaaaa', $2, ARRAY['admin:full'], $3)`,
		userID, sum("ska_adminfull_exp"), time.Now().Add(90*24*time.Hour)); err != nil {
		t.Fatalf("admin:full with <=90d expires_at failed: %v", err)
	}

	// api_idempotency_keys: valid in_progress insert succeeds.
	reqHash := sum("payload-1")
	if _, err := pool.Exec(ctx, `
		INSERT INTO api_idempotency_keys (user_id, route, key, claim_token, request_hash, status)
		VALUES ($1, 'POST /api/v1/activities/upload', 'key-1', $2, $3, 'in_progress')`,
		userID, uuid.NewString(), reqHash); err != nil {
		t.Fatalf("valid in_progress idempotency insert failed: %v", err)
	}

	// api_idempotency_keys: in_progress with response fields rejected.
	if _, err := pool.Exec(ctx, `
		INSERT INTO api_idempotency_keys (user_id, route, key, claim_token, request_hash, status, response_status_code, response_content_type, response_body)
		VALUES ($1, 'POST /api/v1/activities/upload', 'key-bad-1', $2, $3, 'in_progress', 201, 'application/json', '{}'::bytea)`,
		userID, uuid.NewString(), reqHash); err == nil {
		t.Fatal("in_progress with response fields accepted, want check constraint failure")
	}

	// api_idempotency_keys: completed without response fields rejected.
	if _, err := pool.Exec(ctx, `
		INSERT INTO api_idempotency_keys (user_id, route, key, claim_token, request_hash, status)
		VALUES ($1, 'POST /api/v1/activities/upload', 'key-bad-2', $2, $3, 'completed')`,
		userID, uuid.NewString(), reqHash); err == nil {
		t.Fatal("completed without response fields accepted, want check constraint failure")
	}

	// api_idempotency_keys: valid completed update succeeds.
	if _, err := pool.Exec(ctx, `
		UPDATE api_idempotency_keys
		   SET status = 'completed',
		       response_status_code = 201,
		       response_content_type = 'application/json',
		       response_body = '{"ok":true}'::bytea
		 WHERE user_id = $1 AND route = 'POST /api/v1/activities/upload' AND key = 'key-1'`,
		userID); err != nil {
		t.Fatalf("valid completed idempotency update failed: %v", err)
	}
}

func TestMigration_UserAPIKeysAndIdempotency_DownUpRoundtrip(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	upSQL, downSQL := migrationSQLFilesByTopic(t, "user_api_keys_and_idempotency")

	// Run down + up inside a transaction and verify roundtrip cleanly,
	// rolling back at the end so the shared test DB schema remains intact.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("down.sql failed: %v", err)
	}

	// Confirm tables are dropped.
	for _, table := range []string{"user_api_keys", "api_idempotency_keys"} {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('public.' || $1) IS NOT NULL`, table).Scan(&exists); err != nil {
			t.Fatalf("check dropped %s: %v", table, err)
		}
		if exists {
			t.Fatalf("expected %s to be dropped by down.sql", table)
		}
	}

	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("re-applying up.sql failed: %v", err)
	}

	// Confirm tables exist again.
	for _, table := range []string{"user_api_keys", "api_idempotency_keys"} {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('public.' || $1) IS NOT NULL`, table).Scan(&exists); err != nil {
			t.Fatalf("check recreated %s: %v", table, err)
		}
		if !exists {
			t.Fatalf("expected %s to exist after re-applying up.sql", table)
		}
	}
}
