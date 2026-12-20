package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func readGearUsageExcludeFusionSourcesMigration(t *testing.T, direction string) string {
	t.Helper()
	files, err := filepath.Glob("*_gear_usage_exclude_fusion_sources." + direction + ".sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("migration files (%s): %v, %v", direction, files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestMigration_GearUsageExcludeFusionSources_Backfill(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	userID := uuid.NewString()
	uname := "mig_gear_" + userID[:8]
	if _, err := tx.Exec(ctx,
		`INSERT INTO users (id, username, email, password_hash) VALUES ($1, $2, $3, 'hash')`,
		userID, uname, uname+"@example.com",
	); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	gearFused := uuid.NewString()
	gearMSLeg := uuid.NewString()
	gearSecMSLeg := uuid.NewString()
	gearUntouched := uuid.NewString()
	for _, g := range []struct {
		id, name string
		dist     float64
		acts     int
	}{
		{gearFused, "Fused Bike", 99999, 9},
		{gearMSLeg, "Tri Bike", 88888, 8},
		{gearSecMSLeg, "Secondary Tri Bike", 77777, 7},
		{gearUntouched, "Untouched Bike", 12345, 3},
	} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO gear (id, user_id, name, type, scope, total_distance_m, total_activities)
			VALUES ($1, $2, $3, 'bike', 'bike', $4, $5)`,
			g.id, userID, g.name, g.dist, g.acts,
		); err != nil {
			t.Fatalf("insert gear %s: %v", g.name, err)
		}
	}

	compFused := uuid.NewString()
	compNullActive := uuid.NewString()
	for _, c := range []struct{ id, name string }{{compFused, "Chain A"}, {compNullActive, "Chain Idle"}} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO gear_components (id, gear_id, name, type, installed_at, total_distance_m, total_activities)
			VALUES ($1, $2, $3, 'component', NOW() - INTERVAL '3 hours', 99999, 9)`,
			c.id, gearFused, c.name,
		); err != nil {
			t.Fatalf("insert component %s: %v", c.name, err)
		}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO component_assignments (component_id, gear_id, installed_at, distance_m, activities_count)
		VALUES ($1, $2, NOW() - INTERVAL '3 hours', 99999, 9)`,
		compFused, gearFused,
	); err != nil {
		t.Fatalf("insert component assignment: %v", err)
	}
	rotGroup := uuid.NewString()
	rotMember := uuid.NewString()
	rotNullActiveMember := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO chain_rotation_groups (id, user_id, gear_id, name, created_at)
		VALUES ($1, $2, $3, 'Rot', NOW() - INTERVAL '2 hours')`,
		rotGroup, userID, gearFused,
	); err != nil {
		t.Fatalf("insert rotation group: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO chain_rotation_members (id, group_id, component_id, position, is_active, total_distance_m, total_activities)
		VALUES ($1, $2, $3, 1, true, 99999, 9),
		       ($4, $2, $5, 2, NULL, 99999, 9)`,
		rotMember, rotGroup, compFused, rotNullActiveMember, compNullActive,
	); err != nil {
		t.Fatalf("insert rotation members: %v", err)
	}

	sourceID := uuid.NewString()
	mergedID := uuid.NewString()
	msParentID := uuid.NewString()
	msLegID := uuid.NewString()
	msMergedID := uuid.NewString()
	secMSParentID := uuid.NewString()
	secMSLegID := uuid.NewString()

	for _, a := range []struct {
		id, sport string
		secondary bool
		dist      float64
	}{
		{sourceID, "cycling", false, 30000},
		{mergedID, "cycling", false, 32000},
		{msParentID, "multisport", false, 0},
		{msLegID, "cycling", false, 40000},
		{msMergedID, "cycling", false, 41000},
		{secMSParentID, "multisport", true, 0},
		{secMSLegID, "cycling", false, 35000},
	} {
		// Insert without parent_id first, then link parents so FK order is satisfied.
		if _, err := tx.Exec(ctx, `
			INSERT INTO activities (id, user_id, sport_type, started_at, distance_m, moving_time_s, elapsed_time_s, is_group_secondary)
			VALUES ($1, $2, $3, NOW() - INTERVAL '1 hour', $4, 3600, 3800, $5)`,
			a.id, userID, a.sport, a.dist, a.secondary,
		); err != nil {
			t.Fatalf("insert activity %s: %v", a.id, err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, mergedID, sourceID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, msMergedID, msParentID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, msParentID, msLegID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, secMSParentID, secMSLegID); err != nil {
		t.Fatal(err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
		VALUES ($1, $2, 'gps', $5), ($3, $4, 'gps', $5)`,
		mergedID, sourceID, msMergedID, msParentID, userID,
	); err != nil {
		t.Fatalf("insert fusion memberships: %v", err)
	}

	for _, assign := range []struct{ actID, gearID string }{
		{sourceID, gearFused},
		{mergedID, gearFused},
		{msLegID, gearMSLeg},
		{secMSLegID, gearSecMSLeg},
	} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
			VALUES ($1, $2, $3, 'primary', 'user')`,
			userID, assign.actID, assign.gearID,
		); err != nil {
			t.Fatalf("assign gear: %v", err)
		}
	}

	upSQL := readGearUsageExcludeFusionSourcesMigration(t, "up")
	// Run twice to verify idempotency.
	for i := range 2 {
		if _, err := tx.Exec(ctx, upSQL); err != nil {
			t.Fatalf("up migration run %d: %v", i+1, err)
		}
	}

	assertRow := func(label, query, id string, wantActs int, wantDist float64) {
		t.Helper()
		var gotActs int
		var gotDist float64
		if err := tx.QueryRow(ctx, query, id).Scan(&gotActs, &gotDist); err != nil {
			t.Fatalf("%s scan: %v", label, err)
		}
		if gotActs != wantActs || gotDist != wantDist {
			t.Fatalf("%s = (%d, %.0f), want (%d, %.0f)", label, gotActs, gotDist, wantActs, wantDist)
		}
	}

	// gearFused should count only mergedID (32000 m, 1 activity), not sourceID.
	assertRow("gearFused", `SELECT total_activities, total_distance_m FROM gear WHERE id = $1`, gearFused, 1, 32000)
	assertRow("compFused", `SELECT total_activities, total_distance_m FROM gear_components WHERE id = $1`, compFused, 1, 32000)
	assertRow("caFused", `SELECT activities_count, distance_m FROM component_assignments WHERE component_id = $1 AND removed_at IS NULL`, compFused, 1, 32000)
	assertRow("rotMember", `SELECT total_activities, total_distance_m FROM chain_rotation_members WHERE id = $1`, rotMember, 1, 32000)
	// Inactive member with is_active IS NULL and last_swapped_at IS NULL must reset all metrics to 0.
	assertRow("rotNullActiveMember", `SELECT total_activities, total_distance_m FROM chain_rotation_members WHERE id = $1`, rotNullActiveMember, 0, 0)
	// gearMSLeg (leg under fused multisport parent) and gearSecMSLeg (leg under group-secondary parent) -> reset to 0.
	assertRow("gearMSLeg", `SELECT total_activities, total_distance_m FROM gear WHERE id = $1`, gearMSLeg, 0, 0)
	assertRow("gearSecMSLeg", `SELECT total_activities, total_distance_m FROM gear WHERE id = $1`, gearSecMSLeg, 0, 0)
	// gearUntouched had no hidden sources -> not modified by targeted backfill.
	assertRow("gearUntouched", `SELECT total_activities, total_distance_m FROM gear WHERE id = $1`, gearUntouched, 3, 12345)
}
