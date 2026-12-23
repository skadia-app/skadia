package database

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestResolveBootstrapAdminIdentity(t *testing.T) {
	cases := []struct {
		name         string
		user         string
		email        string
		wantEmail    string
		wantUsername string
		wantErr      bool
	}{
		{name: "disabled", user: "", email: "", wantEmail: "", wantUsername: ""},
		{name: "plain username without email is rejected", user: "  admin  ", wantErr: true},
		{name: "username plus email", user: "AdminUser", email: " Admin@example.org ", wantEmail: "admin@example.org", wantUsername: "AdminUser"},
		{name: "email only derives username", user: "", email: "owner@example.org", wantEmail: "owner@example.org", wantUsername: "owner"},
		{name: "legacy email in user variable", user: "Admin@example.com", wantEmail: "admin@example.com", wantUsername: "admin"},
		{name: "invalid email", user: "admin", email: "not-an-email", wantErr: true},
		{name: "display-name form is rejected", user: "admin", email: "Admin <admin@example.org>", wantErr: true},
		{name: "dotted local part is sanitised", email: "jane.doe@example.org", wantEmail: "jane.doe@example.org", wantUsername: "jane_doe"},
		{name: "plus and dash are sanitised", user: "a+b-c@example.org", wantEmail: "a+b-c@example.org", wantUsername: "a_b_c"},
		{name: "short local part is padded", email: "ab@example.org", wantEmail: "ab@example.org", wantUsername: "ab_"},
		{name: "leading symbol is dropped", email: "_.x@example.org", wantEmail: "_.x@example.org", wantUsername: "x__"},
		{name: "long local part is truncated", email: "abcdefghijabcdefghijabcdefghijXYZ@example.org", wantEmail: "abcdefghijabcdefghijabcdefghijxyz@example.org", wantUsername: "abcdefghijabcdefghijabcdefghij"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotEmail, gotUser, err := ResolveBootstrapAdminIdentity(tc.user, tc.email)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ResolveBootstrapAdminIdentity(%q, %q) = (%q, %q, nil), want error", tc.user, tc.email, gotEmail, gotUser)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveBootstrapAdminIdentity(%q, %q) error: %v", tc.user, tc.email, err)
			}
			if gotEmail != tc.wantEmail || gotUser != tc.wantUsername {
				t.Errorf("ResolveBootstrapAdminIdentity(%q, %q) = (%q, %q), want (%q, %q)",
					tc.user, tc.email, gotEmail, gotUser, tc.wantEmail, tc.wantUsername)
			}
		})
	}
}

// isolatedDevUserReconcileDB creates a temporary schema with users, tags,
// automation_rules, user_file_schemas, activities, and oauth_connections
// connected by real foreign keys so pg_constraint inspection is exercised
// end-to-end without touching public.users.
func isolatedDevUserReconcileDB(t *testing.T) *DB {
	t.Helper()
	ctx := context.Background()
	mainPool := testdb.Open(t)
	schema := "devrec_" + strings.ReplaceAll(uuid.NewString(), "-", "")

	if _, err := mainPool.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = mainPool.Exec(context.Background(), `DROP SCHEMA IF EXISTS `+schema+` CASCADE`)
	})

	ddls := []string{
		`CREATE TABLE ` + schema + `.users (LIKE public.users INCLUDING ALL)`,
		`CREATE TABLE ` + schema + `.tags (
			id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
			user_id uuid NOT NULL REFERENCES ` + schema + `.users(id) ON DELETE CASCADE,
			name text NOT NULL,
			is_system boolean NOT NULL DEFAULT false
		)`,
		`CREATE TABLE ` + schema + `.automation_rules (
			id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
			user_id uuid NOT NULL REFERENCES ` + schema + `.users(id) ON DELETE CASCADE,
			name text NOT NULL,
			is_system boolean NOT NULL DEFAULT false
		)`,
		`CREATE TABLE ` + schema + `.user_file_schemas (
			user_id uuid NOT NULL REFERENCES ` + schema + `.users(id) ON DELETE CASCADE,
			file_type text NOT NULL,
			schema_template text NOT NULL,
			PRIMARY KEY (user_id, file_type)
		)`,
		`CREATE TABLE ` + schema + `.activities (
			id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
			user_id uuid NOT NULL REFERENCES ` + schema + `.users(id) ON DELETE CASCADE
		)`,
		`CREATE TABLE ` + schema + `.oauth_connections (
			id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
			user_id uuid NOT NULL REFERENCES ` + schema + `.users(id) ON DELETE CASCADE
		)`,
		`CREATE TABLE ` + schema + `.workshop_takeover_checks (
			user_id uuid PRIMARY KEY REFERENCES ` + schema + `.users(id) ON DELETE CASCADE,
			outcome text NOT NULL
		)`,
		`CREATE TABLE ` + schema + `.workshop_accounts (
			user_id uuid PRIMARY KEY REFERENCES ` + schema + `.users(id) ON DELETE CASCADE,
			taken_over_at timestamptz
		)`,
	}
	for _, ddl := range ddls {
		if _, err := mainPool.Exec(ctx, ddl); err != nil {
			t.Fatalf("create isolated table: %v\nSQL: %s", err, ddl)
		}
	}

	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatalf("parse test dsn: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema + ",public"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("open isolated pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return &DB{Pool: pool}
}

func seedPlaceholderDevUser(t *testing.T, db *DB) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO users (id, username, display_name, email, is_admin, is_active)
		VALUES ($1, 'dev', 'Dev User', 'dev@localhost', true, true)
	`, DevAuthUserID); err != nil {
		t.Fatalf("seed placeholder dev user: %v", err)
	}
}

func TestReconcileDevAuthUser_DeletesUntouchedPlaceholderWithSystemArtifacts(t *testing.T) {
	ctx := context.Background()
	db := isolatedDevUserReconcileDB(t)
	seedPlaceholderDevUser(t, db)

	// Simulate auto-seeded system artifacts, migration-000270 starter tags/rules,
	// and migration-000009/000232 default schemas.
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO tags (user_id, name, is_system) VALUES
			($1, 'e-bike', true),
			($1, 'Intervalltraining', false),
			($1, 'Mit Einkehr', false),
			($1, 'Grenzquerung', false)
	`, DevAuthUserID); err != nil {
		t.Fatalf("seed system and starter tags: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO automation_rules (user_id, name, is_system) VALUES
			($1, 'auto-tag', true),
			($1, 'Laufdistanz', false),
			($1, 'Grenzquerung', false)
	`, DevAuthUserID); err != nil {
		t.Fatalf("seed system and starter rules: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO user_file_schemas (user_id, file_type, schema_template) VALUES
			($1, 'activity', '{year}/{month}/{day}_{sport}_{city}'),
			($1, 'media', '{year}/{month}/{day}_{title}'),
			($1, 'document', '{year}/{category}_{title}'),
			($1, 'health', '{year}/{month}/{day}_{type}'),
			($1, 'route', '{sport}/{title}')
	`, DevAuthUserID); err != nil {
		t.Fatalf("seed default file schemas: %v", err)
	}

	res, err := db.ReconcileDevAuthUser(ctx, false)
	if err != nil {
		t.Fatalf("ReconcileDevAuthUser(false): %v", err)
	}
	if res != DevUserReconcileDeleted {
		t.Fatalf("got result %q, want %q", res, DevUserReconcileDeleted)
	}

	var count int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE deleted_at IS NULL`).Scan(&count); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected 0 users after cleanup, got %d", count)
	}

	// Second call is a fast no-op.
	res2, err := db.ReconcileDevAuthUser(ctx, false)
	if err != nil {
		t.Fatalf("second ReconcileDevAuthUser(false): %v", err)
	}
	if res2 != DevUserReconcileAbsent {
		t.Fatalf("got result %q, want %q", res2, DevUserReconcileAbsent)
	}
}

// The workshop takeover checks migration and its trigger on users give
// every account a pending takeover check. The outcome of that background evaluation is not data of the
// account, so it must not keep the placeholder; the row goes with it.
func TestReconcileDevAuthUser_IgnoresWorkshopTakeoverChecks(t *testing.T) {
	ctx := context.Background()

	for _, outcome := range []string{"pending", "error"} {
		t.Run(outcome, func(t *testing.T) {
			db := isolatedDevUserReconcileDB(t)
			seedPlaceholderDevUser(t, db)
			if _, err := db.Pool.Exec(ctx, `INSERT INTO workshop_takeover_checks (user_id, outcome) VALUES ($1, $2)`, DevAuthUserID, outcome); err != nil {
				t.Fatalf("seed takeover check: %v", err)
			}
			res, err := db.ReconcileDevAuthUser(ctx, false)
			if err != nil {
				t.Fatalf("ReconcileDevAuthUser(false): %v", err)
			}
			if res != DevUserReconcileDeleted {
				t.Fatalf("got result %q, want %q", res, DevUserReconcileDeleted)
			}
			var users, checks int
			if err := db.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM users), (SELECT count(*) FROM workshop_takeover_checks)`).Scan(&users, &checks); err != nil {
				t.Fatalf("count rows: %v", err)
			}
			if users != 0 || checks != 0 {
				t.Fatalf("got %d users and %d takeover checks, want none", users, checks)
			}
		})
	}

	// A workshop account still counts: the user worked with the workshop.
	t.Run("workshop account", func(t *testing.T) {
		db := isolatedDevUserReconcileDB(t)
		seedPlaceholderDevUser(t, db)
		for _, stmt := range []string{
			`INSERT INTO workshop_accounts (user_id, taken_over_at) VALUES ($1, now())`,
			`INSERT INTO workshop_takeover_checks (user_id, outcome) VALUES ($1, 'activated')`,
		} {
			if _, err := db.Pool.Exec(ctx, stmt, DevAuthUserID); err != nil {
				t.Fatalf("seed workshop account: %v", err)
			}
		}
		res, err := db.ReconcileDevAuthUser(ctx, false)
		if err != nil {
			t.Fatalf("ReconcileDevAuthUser(false): %v", err)
		}
		if res != DevUserReconcileDeactivated {
			t.Fatalf("got result %q, want %q", res, DevUserReconcileDeactivated)
		}
	})
}

func TestReconcileDevAuthUser_PreservesDataAndDeactivatesUsedDevUser(t *testing.T) {
	ctx := context.Background()
	db := isolatedDevUserReconcileDB(t)
	seedPlaceholderDevUser(t, db)

	if _, err := db.Pool.Exec(ctx, `INSERT INTO activities (user_id) VALUES ($1)`, DevAuthUserID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}

	res, err := db.ReconcileDevAuthUser(ctx, false)
	if err != nil {
		t.Fatalf("ReconcileDevAuthUser(false): %v", err)
	}
	if res != DevUserReconcileDeactivated {
		t.Fatalf("got result %q, want %q", res, DevUserReconcileDeactivated)
	}

	var isActive bool
	if err := db.Pool.QueryRow(ctx, `SELECT is_active FROM users WHERE id = $1`, DevAuthUserID).Scan(&isActive); err != nil {
		t.Fatalf("query dev user: %v", err)
	}
	if isActive {
		t.Fatal("expected used passwordless dev user to be deactivated when DEV_AUTH=false")
	}

	var actCount int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM activities WHERE user_id = $1`, DevAuthUserID).Scan(&actCount); err != nil {
		t.Fatalf("count activities: %v", err)
	}
	if actCount != 1 {
		t.Fatalf("expected dev activity to be preserved, got %d", actCount)
	}

	// Enabling DEV_AUTH=true reactivates the user cleanly.
	resOn, err := db.ReconcileDevAuthUser(ctx, true)
	if err != nil {
		t.Fatalf("ReconcileDevAuthUser(true): %v", err)
	}
	if resOn != DevUserReconcileEnsured {
		t.Fatalf("got result %q, want %q", resOn, DevUserReconcileEnsured)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT is_active FROM users WHERE id = $1`, DevAuthUserID).Scan(&isActive); err != nil {
		t.Fatalf("query reactivated dev user: %v", err)
	}
	if !isActive {
		t.Fatal("expected DEV_AUTH=true to reactivate dev user")
	}
}

func TestReconcileDevAuthUser_PreservesCustomTagOrPasswordUser(t *testing.T) {
	ctx := context.Background()

	t.Run("custom non-system tag prevents deletion", func(t *testing.T) {
		db := isolatedDevUserReconcileDB(t)
		seedPlaceholderDevUser(t, db)
		if _, err := db.Pool.Exec(ctx, `INSERT INTO tags (user_id, name, is_system) VALUES ($1, 'my-custom-tag', false)`, DevAuthUserID); err != nil {
			t.Fatalf("insert custom tag: %v", err)
		}
		res, err := db.ReconcileDevAuthUser(ctx, false)
		if err != nil {
			t.Fatalf("ReconcileDevAuthUser(false): %v", err)
		}
		if res != DevUserReconcileDeactivated {
			t.Fatalf("got result %q, want %q", res, DevUserReconcileDeactivated)
		}
	})

	t.Run("user with password is left untouched and active", func(t *testing.T) {
		db := isolatedDevUserReconcileDB(t)
		seedPlaceholderDevUser(t, db)
		if _, err := db.Pool.Exec(ctx, `UPDATE users SET password_hash = '$argon2id$stub' WHERE id = $1`, DevAuthUserID); err != nil {
			t.Fatalf("set password_hash: %v", err)
		}
		res, err := db.ReconcileDevAuthUser(ctx, false)
		if err != nil {
			t.Fatalf("ReconcileDevAuthUser(false): %v", err)
		}
		if res != DevUserReconcilePreserved {
			t.Fatalf("got result %q, want %q", res, DevUserReconcilePreserved)
		}
		var isActive bool
		if err := db.Pool.QueryRow(ctx, `SELECT is_active FROM users WHERE id = $1`, DevAuthUserID).Scan(&isActive); err != nil {
			t.Fatalf("query user: %v", err)
		}
		if !isActive {
			t.Fatal("expected password-bearing user to remain active")
		}
	})
}

func TestReconcileDevAuthUser_CreatesUserWhenDevAuthEnabled(t *testing.T) {
	ctx := context.Background()
	db := isolatedDevUserReconcileDB(t)

	res, err := db.ReconcileDevAuthUser(ctx, true)
	if err != nil {
		t.Fatalf("ReconcileDevAuthUser(true): %v", err)
	}
	if res != DevUserReconcileEnsured {
		t.Fatalf("got result %q, want %q", res, DevUserReconcileEnsured)
	}

	var username, email string
	var isAdmin, isActive, verified bool
	if err := db.Pool.QueryRow(ctx,
		`SELECT username, email, is_admin, is_active, email_verified FROM users WHERE id = $1`,
		DevAuthUserID,
	).Scan(&username, &email, &isAdmin, &isActive, &verified); err != nil {
		t.Fatalf("query created dev user: %v", err)
	}
	if username != "dev" || email != "dev@localhost" || !isAdmin || !isActive || !verified {
		t.Fatalf("unexpected dev user row: username=%q email=%q admin=%v active=%v verified=%v",
			username, email, isAdmin, isActive, verified)
	}
}

func TestReconcileDevAuthUser_RespectsForceRLSUnderNonSuperuserRole(t *testing.T) {
	ctx := context.Background()
	mainPool := testdb.Open(t)
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")
	schema := "devrec_rls_" + suffix
	role := "devrec_role_" + suffix

	if _, err := mainPool.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = mainPool.Exec(context.Background(), `DROP SCHEMA IF EXISTS `+schema+` CASCADE`)
	})

	ddls := []string{
		`CREATE TABLE ` + schema + `.users (LIKE public.users INCLUDING ALL)`,
		`CREATE TABLE ` + schema + `.automation_rules (
			id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
			user_id uuid NOT NULL REFERENCES ` + schema + `.users(id) ON DELETE CASCADE,
			name text NOT NULL,
			is_system boolean NOT NULL DEFAULT false
		)`,
		`CREATE TABLE ` + schema + `.oauth_connections (
			id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
			user_id uuid NOT NULL REFERENCES ` + schema + `.users(id) ON DELETE CASCADE
		)`,
	}
	for _, ddl := range ddls {
		if _, err := mainPool.Exec(ctx, ddl); err != nil {
			t.Fatalf("setup schema DDL: %v\nSQL: %s", err, ddl)
		}
	}

	if _, err := mainPool.Exec(ctx, `
		INSERT INTO `+schema+`.users (id, username, display_name, email, is_admin, is_active)
		VALUES ($1, 'dev', 'Dev User', 'dev@localhost', true, true)
	`, DevAuthUserID); err != nil {
		t.Fatalf("seed dev user: %v", err)
	}
	if _, err := mainPool.Exec(ctx, `
		INSERT INTO `+schema+`.automation_rules (user_id, name, is_system)
		VALUES ($1, 'my-custom-rule', false)
	`, DevAuthUserID); err != nil {
		t.Fatalf("seed custom automation rule: %v", err)
	}

	rlsDDLs := []string{
		`ALTER TABLE ` + schema + `.automation_rules ENABLE ROW LEVEL SECURITY`,
		`ALTER TABLE ` + schema + `.automation_rules FORCE ROW LEVEL SECURITY`,
		`CREATE POLICY automation_rules_owner_all ON ` + schema + `.automation_rules
			FOR ALL TO PUBLIC
			USING (user_id = current_setting('app.current_user_id', true)::uuid)
			WITH CHECK (user_id = current_setting('app.current_user_id', true)::uuid)`,
	}
	for _, ddl := range rlsDDLs {
		if _, err := mainPool.Exec(ctx, ddl); err != nil {
			t.Fatalf("setup RLS DDL: %v\nSQL: %s", err, ddl)
		}
	}

	var isSuperuser string
	if err := mainPool.QueryRow(ctx, `SELECT current_setting('is_superuser')`).Scan(&isSuperuser); err != nil {
		t.Fatalf("check is_superuser: %v", err)
	}

	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatalf("parse test dsn: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema + ",public"

	if isSuperuser == "on" {
		if _, err := mainPool.Exec(ctx, `CREATE ROLE `+role+` NOLOGIN NOBYPASSRLS`); err != nil {
			t.Fatalf("create non-superuser role: %v", err)
		}
		t.Cleanup(func() {
			_, _ = mainPool.Exec(context.Background(), `DROP OWNED BY `+role)
			_, _ = mainPool.Exec(context.Background(), `DROP ROLE IF EXISTS `+role)
		})
		for _, grant := range []string{
			`GRANT USAGE ON SCHEMA ` + schema + ` TO ` + role,
			`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA ` + schema + ` TO ` + role,
			`GRANT EXECUTE ON FUNCTION pg_catalog.set_config(text, text, boolean) TO ` + role,
		} {
			if _, err := mainPool.Exec(ctx, grant); err != nil {
				t.Fatalf("grant role privileges: %v", err)
			}
		}
		cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, `SET ROLE `+role)
			return err
		}
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("open non-superuser pool: %v", err)
	}
	t.Cleanup(pool.Close)

	db := &DB{Pool: pool}
	res, err := db.ReconcileDevAuthUser(ctx, false)
	if err != nil {
		t.Fatalf("ReconcileDevAuthUser(false): %v", err)
	}
	if res != DevUserReconcileDeactivated {
		t.Fatalf("got result %q, want %q (FORCE RLS must not hide custom automation_rules)", res, DevUserReconcileDeactivated)
	}

	var ruleCount int
	if _, err := mainPool.Exec(ctx, `ALTER TABLE `+schema+`.automation_rules NO FORCE ROW LEVEL SECURITY`); err != nil {
		t.Fatalf("disable force RLS for verification: %v", err)
	}
	if err := mainPool.QueryRow(ctx, `SELECT count(*) FROM `+schema+`.automation_rules WHERE user_id = $1`, DevAuthUserID).Scan(&ruleCount); err != nil {
		t.Fatalf("count rules: %v", err)
	}
	if ruleCount != 1 {
		t.Fatalf("expected custom automation rule to survive reconciliation, got %d", ruleCount)
	}
}
