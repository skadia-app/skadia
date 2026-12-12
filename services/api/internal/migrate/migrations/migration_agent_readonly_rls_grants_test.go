package migrations_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestMigration_AgentReadonlyRLSGrants_PrivilegesAndIsolation(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	userOwnedTables := []string{
		"analytics_cache",
		"background_jobs",
		"devices",
		"gear_documents",
		"health_daily_summary",
		"planned_routes",
		"activity_climbs",
		"activity_detected_laps",
		"activity_enrichment_meta",
		"activity_enrichments",
		"activity_sensors",
		"activity_weather",
		"gear_service_events",
		"gear_service_intervals",
	}
	for _, table := range userOwnedTables {
		var hasSelect bool
		if err := pool.QueryRow(ctx, `SELECT has_table_privilege(public.skadia_db_role('skadia_readonly'), $1, 'SELECT')`, table).Scan(&hasSelect); err != nil {
			t.Fatalf("check SELECT privilege on %s: %v", table, err)
		}
		if !hasSelect {
			t.Errorf("skadia_readonly lacks SELECT on %s", table)
		}
		var rlsEnabled bool
		if err := pool.QueryRow(ctx, `SELECT rowsecurity FROM pg_tables WHERE schemaname = 'public' AND tablename = $1`, table).Scan(&rlsEnabled); err != nil {
			t.Fatalf("check RLS on %s: %v", table, err)
		}
		if !rlsEnabled {
			t.Errorf("RLS not enabled on %s", table)
		}
	}

	for _, table := range []string{"osm_pois", "osm_ways", "osm_routes"} {
		var hasSelect bool
		if err := pool.QueryRow(ctx, `SELECT has_table_privilege(public.skadia_db_role('skadia_readonly'), $1, 'SELECT')`, table).Scan(&hasSelect); err != nil {
			t.Fatalf("check SELECT privilege on %s: %v", table, err)
		}
		if !hasSelect {
			t.Errorf("skadia_readonly lacks SELECT on %s", table)
		}
	}

	// Verify cross-user isolation on analytics_cache using skadia_readonly.
	userA := uuid.NewString()
	userB := uuid.NewString()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx)

	for i, uid := range []string{userA, userB} {
		if _, err := tx.Exec(ctx,
			`INSERT INTO users (id, username, email, password_hash) VALUES ($1, $2, $3, 'hash')`,
			uid, "ro_rls_user_"+uid[:8], "ro_rls_"+uid[:8]+"@example.test",
		); err != nil {
			t.Fatalf("insert user %d: %v", i, err)
		}
	}

	// Seed rows owned by userA across all 4 policy shapes:
	// 1) direct UUID (analytics_cache)
	// 2) direct TEXT (background_jobs)
	// 3) via_activity (activity_weather)
	// 4) via_component (gear_service_events)
	if _, err := tx.Exec(ctx, `
		INSERT INTO analytics_cache (user_id, cache_key, computed_at, expires_at, data)
		VALUES ($1, 'readiness', NOW(), NOW() + INTERVAL '1 hour', '{"score":88}'::jsonb)
	`, userA); err != nil {
		t.Fatalf("insert analytics_cache: %v", err)
	}
	jobID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO background_jobs (id, user_id, job_type, status)
		VALUES ($1, $2, 'recompute', 'completed')
	`, jobID, userA); err != nil {
		t.Fatalf("insert background_jobs: %v", err)
	}
	actID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, started_at, distance_m, elapsed_time_s)
		VALUES ($1, $2, 'RLS Test Run', 'running', NOW(), 5000, 1800)
	`, actID, userA); err != nil {
		t.Fatalf("insert activities: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_weather (activity_id, reading_type, temp_c)
		VALUES ($1, 'single', 15.0)
	`, actID); err != nil {
		t.Fatalf("insert activity_weather: %v", err)
	}
	gearID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO gear (id, user_id, name, type, scope, applicable_sport_predicates)
		VALUES ($1, $2, 'RLS Bike', 'bike', 'bike', '[]')
	`, gearID, userA); err != nil {
		t.Fatalf("insert gear: %v", err)
	}
	compID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO gear_components (id, gear_id, name, type)
		VALUES ($1, $2, 'RLS Chain', 'chain')
	`, compID, gearID); err != nil {
		t.Fatalf("insert gear_components: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO gear_service_events (id, component_id, performed_at, description)
		VALUES ($1, $2, NOW(), 'Waxed chain')
	`, uuid.NewString(), compID); err != nil {
		t.Fatalf("insert gear_service_events: %v", err)
	}

	if _, err := tx.Exec(ctx, `SELECT set_config('role', public.skadia_db_role('skadia_readonly'), true)`); err != nil {
		t.Fatalf("set role skadia_readonly: %v", err)
	}

	checks := []struct {
		name  string
		query string
	}{
		{name: "analytics_cache (direct uuid)", query: `SELECT COUNT(*) FROM analytics_cache WHERE cache_key = 'readiness'`},
		{name: "background_jobs (direct text)", query: `SELECT COUNT(*) FROM background_jobs WHERE id = '` + jobID + `'`},
		{name: "activity_weather (via_activity)", query: `SELECT COUNT(*) FROM activity_weather WHERE activity_id = '` + actID + `'`},
		{name: "gear_service_events (via_component)", query: `SELECT COUNT(*) FROM gear_service_events WHERE component_id = '` + compID + `'`},
	}

	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userB); err != nil {
		t.Fatalf("set app.current_user_id userB: %v", err)
	}
	for _, tc := range checks {
		var count int
		if err := tx.QueryRow(ctx, tc.query).Scan(&count); err != nil {
			t.Fatalf("%s as userB: %v", tc.name, err)
		}
		if count != 0 {
			t.Fatalf("%s: userB saw %d rows from userA, want 0", tc.name, count)
		}
	}

	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userA); err != nil {
		t.Fatalf("set app.current_user_id userA: %v", err)
	}
	for _, tc := range checks {
		var count int
		if err := tx.QueryRow(ctx, tc.query).Scan(&count); err != nil {
			t.Fatalf("%s as userA: %v", tc.name, err)
		}
		if count != 1 {
			t.Fatalf("%s: userA saw %d rows, want 1", tc.name, count)
		}
	}
}
