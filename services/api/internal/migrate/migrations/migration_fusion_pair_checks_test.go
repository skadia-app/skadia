package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func readFusionPairChecksMigration(t *testing.T, direction string) string {
	t.Helper()
	files, err := filepath.Glob("*_fusion_pair_checks." + direction + ".sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("migration files: %v, %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The upgrade leaves candidates, dismissals and the sequences alone and starts
// without compared pairs. Both directions run in a transaction.
func TestMigration_FusionPairChecks_RoundTrip(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	userID, first, second := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if first > second {
		first, second = second, first
	}
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{readFusionPairChecksMigration(t, "down"), nil},
		{`INSERT INTO users (id, username, email, email_verified, registration_source)
		  VALUES ($1::uuid, 'pair-' || $1::text, $1::text || '@example.com', true, 'test')`, []any{userID}},
		{`INSERT INTO activities (id, user_id, started_at, sport_type, has_gps)
		  SELECT id, $1, now(), 'cycling', true FROM unnest(ARRAY[$2, $3]::uuid[]) id`, []any{userID, first, second}},
		{`INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent, dismissed_at)
		  VALUES ($1::uuid::text, $2, $3, 90, now())`, []any{userID, first, second}},
		{readFusionPairChecksMigration(t, "up"), nil},
	} {
		if _, err := tx.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("%.60s: %v", stmt.sql, err)
		}
	}

	var dismissed, checks int
	var stale bool
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM fusion_candidates WHERE user_id = $1::uuid::text AND dismissed_at IS NOT NULL AND announced),
		       (SELECT count(*) FROM fusion_pair_checks WHERE user_id = $1::uuid),
		       (SELECT fusion_invalidation_seq > fusion_computed_seq FROM users WHERE id = $1::uuid)`,
		userID).Scan(&dismissed, &checks, &stale); err != nil {
		t.Fatal(err)
	}
	if dismissed != 1 || checks != 0 || !stale {
		t.Fatalf("after up: dismissed=%d checks=%d stale=%v, want 1, 0, true", dismissed, checks, stale)
	}

	// Rows disappear with their activity and with the account.
	var left int
	if _, err := tx.Exec(ctx, `
		INSERT INTO fusion_pair_checks VALUES ($1, $2, $3, 'x', true)`, userID, first, second); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM activities WHERE id = $1`, second); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM fusion_pair_checks WHERE user_id = $1`, userID).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("checks of a deleted activity = %d, want 0", left)
	}

	if _, err := tx.Exec(ctx, readFusionPairChecksMigration(t, "down")); err != nil {
		t.Fatalf("down: %v", err)
	}
	var gone bool
	if err := tx.QueryRow(ctx, `
		SELECT to_regclass('public.fusion_pair_checks') IS NULL
		   AND NOT EXISTS (SELECT FROM pg_attribute
		                   WHERE attrelid = 'public.fusion_candidates'::regclass AND attname = 'announced' AND NOT attisdropped)`,
	).Scan(&gone); err != nil {
		t.Fatal(err)
	}
	if !gone {
		t.Fatal("the table or the column still exists after the down migration")
	}
}

// Only the owner reads the table. The restricted roles have no right on it, not
// even on single columns, and row security is on in case one gets a grant.
func TestMigration_FusionPairChecks_NoAccessForRestrictedRoles(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	for _, base := range []string{"skadia_readonly", "skadia_sql_agent", "skadia_request", "skadia_tiles"} {
		var exists, table, column bool
		if err := pool.QueryRow(ctx, `
			SELECT count(*) > 0,
			       COALESCE(bool_or(has_table_privilege(r.oid, 'public.fusion_pair_checks', p.name)), false),
			       COALESCE(bool_or(p.name <> 'DELETE' AND has_any_column_privilege(r.oid, 'public.fusion_pair_checks', NULLIF(p.name, 'DELETE'))), false)
			FROM pg_roles r CROSS JOIN unnest(ARRAY['SELECT', 'INSERT', 'UPDATE', 'DELETE']) AS p(name)
			WHERE r.rolname = public.skadia_db_role($1::name)`, base).Scan(&exists, &table, &column); err != nil {
			t.Fatalf("%s: %v", base, err)
		}
		if !exists {
			t.Errorf("%s: the role does not exist", base)
		}
		if table || column {
			t.Errorf("%s: table access = %t, column access = %t, want none", base, table, column)
		}
	}
	var rowSecurity, public bool
	if err := pool.QueryRow(ctx, `
		SELECT c.relrowsecurity, EXISTS (SELECT FROM aclexplode(c.relacl) acl WHERE acl.grantee = 0)
		FROM pg_class c WHERE c.oid = 'public.fusion_pair_checks'::regclass`).Scan(&rowSecurity, &public); err != nil {
		t.Fatal(err)
	}
	if !rowSecurity || public {
		t.Errorf("row security = %t, granted to PUBLIC = %t, want true and false", rowSecurity, public)
	}
}
