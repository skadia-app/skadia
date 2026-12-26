package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_SQLAgentRole_PrivilegesRLSAndRoundTrip(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	expectedRLS := []string{
		"activities", "activity_laps", "activity_splits", "activity_intervals",
		"activity_detected_laps", "activity_climbs", "activity_geo_tags", "activity_stops",
		"activity_rr_intervals", "activity_photos", "activity_gear_assignments",
		"activity_weather", "activity_enrichments", "activity_sensors",
		// Granted by the activity_value_decisions_sql_agent_access migration.
		"activity_value_decisions",
		"health_snapshots", "health_sleep", "health_weight_entries", "health_daily_summary",
		"gear", "gear_components", "gear_service_events", "gear_service_intervals",
		"segments", "segment_efforts", "pmc_daily", "user_daily_features",
		"tags", "activity_tags", "planned_routes", "automation_rules",
		"devices", "workouts", "workout_steps",
	}
	expectedOSM := []string{
		"osm_pois", "osm_ways", "osm_pistes", "osm_glaciers",
		"osm_wetlands", "osm_routes", "osm_import_regions",
	}
	expectedAll := make(map[string]bool, len(expectedRLS)+len(expectedOSM))
	for _, tbl := range expectedRLS {
		expectedAll[tbl] = true
	}
	for _, tbl := range expectedOSM {
		expectedAll[tbl] = true
	}

	var rolCanLogin bool
	if err := pool.QueryRow(ctx, `SELECT rolcanlogin FROM pg_roles WHERE rolname = public.skadia_db_role('skadia_sql_agent')`).Scan(&rolCanLogin); err != nil {
		t.Fatalf("query skadia_sql_agent role: %v", err)
	}
	if rolCanLogin {
		t.Fatal("skadia_sql_agent must be NOLOGIN")
	}
	var isMember, reverseMember bool
	if err := pool.QueryRow(ctx, `SELECT pg_has_role(public.skadia_db_role('skadia_readonly'), public.skadia_db_role('skadia_sql_agent'), 'MEMBER')`).Scan(&isMember); err != nil || !isMember {
		t.Fatalf("skadia_readonly must be a member of skadia_sql_agent (isMember=%v err=%v)", isMember, err)
	}
	if err := pool.QueryRow(ctx, `SELECT pg_has_role(public.skadia_db_role('skadia_sql_agent'), public.skadia_db_role('skadia_readonly'), 'MEMBER')`).Scan(&reverseMember); err != nil || reverseMember {
		t.Fatalf("skadia_sql_agent must NOT inherit from skadia_readonly (reverseMember=%v err=%v)", reverseMember, err)
	}

	// Verify exact 1:1 SELECT grant set across all non-extension public tables.
	rows, err := pool.Query(ctx, `
		SELECT c.relname, c.relrowsecurity
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public'
		  AND c.relkind IN ('r', 'p')
		  AND NOT EXISTS (
			  SELECT 1 FROM pg_depend d
			  WHERE d.objid = c.oid AND d.deptype = 'e'
		  )
		ORDER BY c.relname
	`)
	if err != nil {
		t.Fatalf("query public tables: %v", err)
	}
	defer rows.Close()

	granted := map[string]bool{}
	rlsEnabled := map[string]bool{}
	for rows.Next() {
		var name string
		var hasRLS bool
		if err := rows.Scan(&name, &hasRLS); err != nil {
			t.Fatalf("scan table row: %v", err)
		}
		var hasSelect bool
		if err := pool.QueryRow(ctx, `SELECT has_table_privilege(public.skadia_db_role('skadia_sql_agent'), $1, 'SELECT')`, "public."+name).Scan(&hasSelect); err != nil {
			t.Fatalf("check SELECT privilege on %s: %v", name, err)
		}
		if hasSelect {
			granted[name] = true
		}
		rlsEnabled[name] = hasRLS
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate public tables: %v", err)
	}

	var extra, missing []string
	for tbl := range granted {
		if !expectedAll[tbl] {
			extra = append(extra, tbl)
		}
	}
	for tbl := range expectedAll {
		if !granted[tbl] {
			missing = append(missing, tbl)
		}
	}
	sort.Strings(extra)
	sort.Strings(missing)
	if len(extra) > 0 || len(missing) > 0 {
		t.Fatalf("skadia_sql_agent SELECT privileges mismatch: extra=%v missing=%v", extra, missing)
	}

	// Verify RLS enabled + explicit skadia_sql_agent policy on all non-OSM tables.
	for _, tbl := range expectedRLS {
		if !rlsEnabled[tbl] {
			t.Errorf("RLS not enabled on %s", tbl)
		}
		var polCount int
		if err := pool.QueryRow(ctx, `
			SELECT COUNT(*)
			FROM pg_policies
			WHERE schemaname = 'public'
			  AND tablename = $1
			  AND cmd = 'SELECT'
			  AND public.skadia_db_role('skadia_sql_agent') = ANY(roles)
			  AND qual LIKE '%app.current_user_id%'
		`, tbl).Scan(&polCount); err != nil {
			t.Fatalf("query pg_policies for %s: %v", tbl, err)
		}
		if polCount == 0 {
			t.Errorf("missing skadia_sql_agent SELECT RLS policy on %s", tbl)
		}
	}

	// Verify DB-level EXECUTE revocation on set_config and dynamic SQL functions.
	for _, fn := range []string{
		"pg_catalog.set_config(text, text, boolean)",
		"pg_catalog.ts_stat(text)",
		"pg_catalog.ts_rewrite(tsquery, text)",
		"pg_catalog.query_to_xml(text, boolean, boolean, text)",
	} {
		var canExec bool
		if err := pool.QueryRow(ctx, `SELECT has_function_privilege(public.skadia_db_role('skadia_sql_agent'), $1, 'EXECUTE')`, fn).Scan(&canExec); err != nil {
			t.Fatalf("check has_function_privilege on %s: %v", fn, err)
		}
		if canExec {
			t.Errorf("skadia_sql_agent unexpectedly retains EXECUTE on %s", fn)
		}
	}
	var roCanSetConfig bool
	if err := pool.QueryRow(ctx, `SELECT has_function_privilege(public.skadia_db_role('skadia_readonly'), 'pg_catalog.set_config(text, text, boolean)', 'EXECUTE')`).Scan(&roCanSetConfig); err != nil || !roCanSetConfig {
		t.Fatalf("skadia_readonly must retain EXECUTE on set_config (can=%v err=%v)", roCanSetConfig, err)
	}

	// Cross-tenant isolation across segments (public/private/shared/revoked),
	// workouts, workout_steps, activities, activity_weather, and gear_service_events.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx)

	userA := uuid.NewString()
	userB := uuid.NewString()
	userC := uuid.NewString()
	for i, uid := range []string{userA, userB, userC} {
		if _, err := tx.Exec(ctx,
			`INSERT INTO users (id, username, email, password_hash) VALUES ($1, $2, $3, 'hash')`,
			uid, "sql_agent_u_"+uid[:8], "sql_agent_"+uid[:8]+"@example.test",
		); err != nil {
			t.Fatalf("insert user %d: %v", i, err)
		}
	}

	// Active shared scope (userB allowed) + revoked shared scope (userB revoked).
	activeScopeID := uuid.NewString()
	revokedScopeID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO object_access_scopes (id, owner_kind, owner_user_id, scope_kind, created_by) VALUES
		($1, 'user', $3, 'manual', $3),
		($2, 'user', $3, 'manual', $3)
	`, activeScopeID, revokedScopeID, userA); err != nil {
		t.Fatalf("insert scopes: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO object_access_grants (id, access_scope_id, principal_kind, principal_user_id, permission, created_at, revoked_at) VALUES
		($1, $3, 'user', $5, 'view', NOW() - INTERVAL '2 minutes', NULL),
		($2, $4, 'user', $5, 'view', NOW() - INTERVAL '2 minutes', NOW() - INTERVAL '1 minute')
	`, uuid.NewString(), uuid.NewString(), activeScopeID, revokedScopeID, userB); err != nil {
		t.Fatalf("insert grants: %v", err)
	}

	segPublic := uuid.NewString()
	segPrivate := uuid.NewString()
	segSharedActive := uuid.NewString()
	segSharedRevoked := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO segments (id, created_by, name, visibility, access_scope_id) VALUES
		($1, $5, 'Public Climb', 'public', NULL),
		($2, $5, 'Private Climb', 'private', NULL),
		($3, $5, 'Shared Active', 'shared', $6),
		($4, $5, 'Shared Revoked', 'shared', $7)
	`, segPublic, segPrivate, segSharedActive, segSharedRevoked, userA, activeScopeID, revokedScopeID); err != nil {
		t.Fatalf("insert segments: %v", err)
	}

	actID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, started_at, distance_m, elapsed_time_s)
		VALUES ($1, $2, 'SQL Agent Run', 'running', NOW(), 5000, 1500)
	`, actID, userA); err != nil {
		t.Fatalf("insert activities: %v", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO activity_weather (activity_id, reading_type, temp_c) VALUES ($1, 'single', 12.0)`, actID); err != nil {
		t.Fatalf("insert activity_weather: %v", err)
	}
	gearID := uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO gear (id, user_id, name, type, scope, applicable_sport_predicates) VALUES ($1, $2, 'Bike', 'bike', 'bike', '[]')`, gearID, userA); err != nil {
		t.Fatalf("insert gear: %v", err)
	}
	compID := uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO gear_components (id, gear_id, name, type) VALUES ($1, $2, 'Chain', 'chain')`, compID, gearID); err != nil {
		t.Fatalf("insert gear_components: %v", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gear_service_events (id, component_id, performed_at, description) VALUES ($1, $2, NOW(), 'Wax')`, uuid.NewString(), compID); err != nil {
		t.Fatalf("insert gear_service_events: %v", err)
	}
	workoutID := uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO workouts (id, user_id, name, source_hash) VALUES ($1, $2, 'Threshold 4x8', 'hash-a')`, workoutID, userA); err != nil {
		t.Fatalf("insert workouts: %v", err)
	}
	stepID := uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO workout_steps (id, workout_id, message_index, step_name) VALUES ($1, $2, 0, 'Warmup')`, stepID, workoutID); err != nil {
		t.Fatalf("insert workout_steps: %v", err)
	}

	runAsSQLAgent := func(uid string, fn func()) {
		t.Helper()
		// Mirror ExecuteSQL order: both settings BEFORE SET LOCAL ROLE skadia_sql_agent.
		if _, err := tx.Exec(ctx, `RESET ROLE`); err != nil {
			t.Fatalf("RESET ROLE: %v", err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, uid); err != nil {
			t.Fatalf("set app.current_user_id: %v", err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.sql_agent_areas', 'activities,gear', true)`); err != nil {
			t.Fatalf("set app.sql_agent_areas: %v", err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('role', public.skadia_db_role('skadia_sql_agent'), true)`); err != nil {
			t.Fatalf("SET LOCAL ROLE skadia_sql_agent: %v", err)
		}
		fn()
	}

	checkSegCount := func(uid string, want int) {
		t.Helper()
		runAsSQLAgent(uid, func() {
			var count int
			if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM segments WHERE id IN ($1, $2, $3, $4)`,
				segPublic, segPrivate, segSharedActive, segSharedRevoked,
			).Scan(&count); err != nil {
				t.Fatalf("count segments: %v", err)
			}
			if count != want {
				t.Fatalf("user %s saw %d segments, want %d", uid, count, want)
			}
		})
	}
	checkSegCount(userA, 4) // owner sees all 4
	checkSegCount(userB, 2) // grantee sees public + active shared (NOT private, NOT revoked shared)
	checkSegCount(userC, 1) // third party sees only public

	// Cross-tenant checks on activities, activity_weather, gear_service_events, workouts, workout_steps.
	checkOwnedTables := func(uid string, want int) {
		t.Helper()
		runAsSQLAgent(uid, func() {
			queries := map[string]string{
				"activities":          `SELECT COUNT(*) FROM activities WHERE id = '` + actID + `'`,
				"activity_weather":    `SELECT COUNT(*) FROM activity_weather WHERE activity_id = '` + actID + `'`,
				"gear_service_events": `SELECT COUNT(*) FROM gear_service_events WHERE component_id = '` + compID + `'`,
				"workouts":            `SELECT COUNT(*) FROM workouts WHERE id = '` + workoutID + `'`,
				"workout_steps":       `SELECT COUNT(*) FROM workout_steps WHERE id = '` + stepID + `'`,
			}
			for name, q := range queries {
				var c int
				if err := tx.QueryRow(ctx, q).Scan(&c); err != nil {
					t.Fatalf("%s as %s: %v", name, uid, err)
				}
				if c != want {
					t.Fatalf("%s as %s: got %d, want %d", name, uid, c, want)
				}
			}
		})
	}
	checkOwnedTables(userB, 0)
	checkOwnedTables(userA, 1)

	_ = tx.Rollback(ctx)

	// Verify .down.sql -> .up.sql round-trip inside a rolled-back transaction.
	downSQL := readMigrationFileBySuffix(t, "_sql_agent_role.down.sql")
	upSQL := readMigrationFileBySuffix(t, "_sql_agent_role.up.sql")

	rtTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin roundtrip tx: %v", err)
	}
	defer rtTx.Rollback(ctx)
	restoreHistoricalRoleGrants(ctx, t, rtTx)

	if _, err := rtTx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("exec down migration: %v", err)
	}
	var fnExists bool
	if err := rtTx.QueryRow(ctx, `SELECT to_regprocedure('public.skadia_current_user_can_view_access_scope(uuid)') IS NOT NULL`).Scan(&fnExists); err != nil {
		t.Fatalf("check function dropped: %v", err)
	}
	if fnExists {
		t.Fatal("skadia_current_user_can_view_access_scope still exists after down migration")
	}
	if _, err := rtTx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("re-exec up migration: %v", err)
	}
	if err := rtTx.QueryRow(ctx, `SELECT to_regprocedure('public.skadia_current_user_can_view_access_scope(uuid)') IS NOT NULL`).Scan(&fnExists); err != nil {
		t.Fatalf("check function recreated: %v", err)
	}
	if !fnExists {
		t.Fatal("skadia_current_user_can_view_access_scope missing after re-applying up migration")
	}
}

// restoreHistoricalRoleGrants puts the original role grants back, so that tx
// can replay a migration from before the installation-specific roles. Call
// it before tx changes anything.
func restoreHistoricalRoleGrants(ctx context.Context, t *testing.T, tx pgx.Tx) {
	t.Helper()
	testdb.LockForRoleReplay(ctx, t, tx)
	// Remove later policies and views that use the installation role helper.
	if _, err := tx.Exec(ctx, readMigrationFileBySuffix(t, "_sql_agent_data_areas.down.sql")); err != nil {
		t.Fatalf("apply SQL agent data areas down: %v", err)
	}
	_, liftDown := migrationSQLFilesByTopic(t, "activity_lift_reads")
	if _, err := tx.Exec(ctx, liftDown); err != nil {
		t.Fatalf("apply activity lift reads down: %v", err)
	}
	_, zoneProfileDown := migrationSQLFilesByTopic(t, "activity_zone_profile")
	if _, err := tx.Exec(ctx, zoneProfileDown); err != nil {
		t.Fatalf("apply activity zone profile down: %v", err)
	}
	_, measurementDown := migrationSQLFilesByTopic(t, "activity_measurement_reads")
	if _, err := tx.Exec(ctx, measurementDown); err != nil {
		t.Fatalf("apply activity measurement reads down: %v", err)
	}
	// The original role migration transfers table grants only and cannot drop a
	// role that still holds newer column grants or policies.
	if _, err := tx.Exec(ctx, readMigrationFileBySuffix(t, "_contribution_outings.down.sql")); err != nil {
		t.Fatalf("apply contribution outings down: %v", err)
	}
	if _, err := tx.Exec(ctx, readMigrationFileBySuffix(t, "_segments_of_counting_activities.down.sql")); err != nil {
		t.Fatalf("apply segments of counting activities down: %v", err)
	}
	if _, err := tx.Exec(ctx, readMigrationFileBySuffix(t, "_workshop_receipt_times_reader.down.sql")); err != nil {
		t.Fatalf("apply workshop receipt times reader down: %v", err)
	}
	if _, err := tx.Exec(ctx, readMigrationFileBySuffix(t, "_workshop_maintenance_reader.down.sql")); err != nil {
		t.Fatalf("apply workshop maintenance reader down: %v", err)
	}
	if _, err := tx.Exec(ctx, readMigrationFileBySuffix(t, "_installation_roles.down.sql")); err != nil {
		t.Fatalf("restore historical role grants: %v", err)
	}
}

func readMigrationFileBySuffix(t *testing.T, suffix string) string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir migrations: %v", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), suffix) {
			raw, err := os.ReadFile(filepath.Join(".", entry.Name()))
			if err != nil {
				t.Fatalf("read %s: %v", entry.Name(), err)
			}
			return string(raw)
		}
	}
	t.Fatalf("migration file with suffix %q not found", suffix)
	return ""
}
