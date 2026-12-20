package database

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// insertGearForUsageTest inserts a minimal gear row (type='bike', scope='bike')
// and registers a cleanup that removes it. Returns the gear UUID.
func insertGearForUsageTest(t *testing.T, db *DB, userID, name string) string {
	t.Helper()
	id := uuid.NewString()
	_, err := db.Pool.Exec(context.Background(), `
		INSERT INTO gear (id, user_id, name, type, scope)
		VALUES ($1, $2, $3, 'bike', 'bike')`, id, userID, name)
	if err != nil {
		t.Fatalf("insert gear: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM gear WHERE id = $1`, id)
	})
	return id
}

// insertComponentForUsageTest inserts a gear_component with installed_at=NOW().
func insertComponentForUsageTest(t *testing.T, db *DB, gearID, name string) string {
	t.Helper()
	id := uuid.NewString()
	_, err := db.Pool.Exec(context.Background(), `
		INSERT INTO gear_components (id, gear_id, name, type, installed_at)
		VALUES ($1, $2, $3, 'component', NOW())`, id, gearID, name)
	if err != nil {
		t.Fatalf("insert component: %v", err)
	}
	return id
}

// insertActivityForUsageTest inserts an activity row and a primary
// activity_gear_assignments link. The legacy activities.gear_id column was
// dropped in migration 000355, so the gear association lives only in
// activity_gear_assignments.
func insertActivityForUsageTest(t *testing.T, db *DB, userID, gearID string, distanceM, movingTimeS, elapsedTimeS, gainM, lossM float64) string {
	t.Helper()
	id := uuid.NewString()
	_, err := db.Pool.Exec(context.Background(), `
		INSERT INTO activities (
			id, user_id, sport_type, started_at,
			distance_m, moving_time_s, elapsed_time_s,
			elevation_gain_m, elevation_loss_m, is_group_secondary
		)
		VALUES ($1, $2, 'cycling', $3, $4, $5, $6, $7, $8, false)`,
		id, userID, time.Now().Add(-time.Hour),
		distanceM, int(movingTimeS), int(elapsedTimeS), gainM, lossM)
	if err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	_, err = db.Pool.Exec(context.Background(), `
		INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
		VALUES ($1, $2, $3, 'primary', 'user')`,
		userID, id, gearID)
	if err != nil {
		t.Fatalf("insert activity gear assignment: %v", err)
	}
	return id
}

// TestUpdateGearStatsIncludesElevationLoss verifies that UpdateGearStats
// aggregates the columns restored in Phase 1 (D1): total_elevation_loss_m
// and total_moving_time_s. Before D1, both were stuck at 0.
func TestUpdateGearStatsIncludesElevationLoss(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Downhill Bike")
	insertActivityForUsageTest(t, db, userID, gearID, 10000, 3000, 3600, 200, 1200)

	if err := db.UpdateGearStatsOwnerVerified(ctx, gearID); err != nil {
		t.Fatalf("UpdateGearStatsOwnerVerified: %v", err)
	}

	gear, err := db.GetGear(ctx, gearID)
	if err != nil {
		t.Fatalf("GetGear: %v", err)
	}
	if gear.TotalElevationLossM != 1200 {
		t.Fatalf("loss = %v, want 1200", gear.TotalElevationLossM)
	}
	if gear.TotalMovingTimeS != 3000 || gear.TotalTimeS != 3600 {
		t.Fatalf("moving/elapsed = %d/%d, want 3000/3600", gear.TotalMovingTimeS, gear.TotalTimeS)
	}
}

// TestUpdateActivityMetricsRefreshesAssignedGearUsage verifies that
// UpdateActivityParserMetrics (the post-refactor equivalent of the backup's
// UpdateActivityMetrics with skipSportType=true) triggers the gear-usage
// refresh wired up in D2.
func TestUpdateActivityMetricsRefreshesAssignedGearUsage(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Trail Bike")
	activityID := insertActivityForUsageTest(t, db, userID, gearID, 1000, 60, 90, 10, 20)
	if err := db.UpdateGearStatsOwnerVerified(ctx, gearID); err != nil {
		t.Fatalf("initial UpdateGearStatsOwnerVerified: %v", err)
	}

	data := &model.ActivityData{
		SportType:      "cycling",
		StartedAt:      time.Now(),
		ElapsedTimeS:   600,
		MovingTimeS:    500,
		DistanceM:      5000,
		ElevationGainM: 200,
		ElevationLossM: 900,
	}

	if err := db.UpdateActivityParserMetrics(ctx, activityID, data); err != nil {
		t.Fatalf("UpdateActivityParserMetrics: %v", err)
	}
	gear, err := db.GetGear(ctx, gearID)
	if err != nil {
		t.Fatalf("GetGear: %v", err)
	}
	if gear.TotalDistanceM != 5000 || gear.TotalElevationLossM != 900 || gear.TotalMovingTimeS != 500 {
		t.Fatalf("gear totals after metric update = distance %.0f loss %.0f moving %d, want 5000/900/500",
			gear.TotalDistanceM, gear.TotalElevationLossM, gear.TotalMovingTimeS)
	}
}

func TestUpdateComponentUsageStatsIgnoresFilteredActivityOverrides(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Trail Bike")
	componentID := insertComponentForUsageTest(t, db, gearID, "Kette")
	if _, err := db.Pool.Exec(ctx, `
		UPDATE gear_components SET installed_at = NOW() - INTERVAL '2 hours' WHERE id = $1`,
		componentID); err != nil {
		t.Fatalf("update component install time: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO component_assignments (component_id, gear_id, installed_at)
		VALUES ($1, $2, NOW() - INTERVAL '2 hours')`,
		componentID, gearID); err != nil {
		t.Fatalf("insert component assignment: %v", err)
	}
	insertActivityForUsageTest(t, db, userID, gearID, 10000, 1800, 2400, 500, 800)
	groupSecondaryID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities (
			id, user_id, sport_type, started_at,
			distance_m, moving_time_s, elapsed_time_s,
			elevation_gain_m, elevation_loss_m, is_group_secondary
		)
		VALUES ($1, $2, 'cycling', NOW() - INTERVAL '1 hour',
		        50000, 5000, 6000, 5000, 4000, true)`,
		groupSecondaryID, userID); err != nil {
		t.Fatalf("insert group-secondary activity: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_gear_assignments
			(user_id, activity_id, gear_id, role_key, source, distance_m_override, moving_time_s_override)
		VALUES ($1, $2, $3, 'primary', 'user', 99999, 9999)`,
		userID, groupSecondaryID, gearID); err != nil {
		t.Fatalf("insert group-secondary assignment: %v", err)
	}

	if err := db.UpdateComponentUsageStatsOwnerVerified(ctx, componentID); err != nil {
		t.Fatalf("UpdateComponentUsageStatsOwnerVerified: %v", err)
	}

	var distance, gain, loss float64
	var moving int64
	if err := db.Pool.QueryRow(ctx, `
		SELECT total_distance_m, total_moving_time_s, total_elevation_gain_m, total_elevation_loss_m
		FROM gear_components WHERE id = $1`, componentID).Scan(&distance, &moving, &gain, &loss); err != nil {
		t.Fatalf("select component totals: %v", err)
	}
	if distance != 10000 || moving != 1800 || gain != 500 || loss != 800 {
		t.Fatalf("component totals = %.0f/%d/%.0f/%.0f, want 10000/1800/500/800",
			distance, moving, gain, loss)
	}
}

// TestUpdateChainRotationMemberStatsResetsWhenUsageDisappears verifies that
// UpdateChainRotationMemberStats (D4) correctly resets a member's totals to
// zero once the underlying activity_gear_assignments rows are deleted.
func TestUpdateChainRotationMemberStatsResetsWhenUsageDisappears(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Gravel Bike")
	componentA := insertComponentForUsageTest(t, db, gearID, "Kette A")
	componentB := insertComponentForUsageTest(t, db, gearID, "Kette B")
	if _, err := db.Pool.Exec(ctx, `UPDATE gear_components SET installed_at = NOW() - INTERVAL '2 hours' WHERE id IN ($1, $2)`, componentA, componentB); err != nil {
		t.Fatalf("update component install time: %v", err)
	}
	activityID := insertActivityForUsageTest(t, db, userID, gearID, 10000, 1800, 2400, 250, 400)
	km := 500.0
	group, err := db.CreateChainRotation(ctx, userID, gearID, &ChainRotationGroupCreate{
		Name:           "Kettenrotation",
		SwapIntervalKM: &km,
		ComponentIDs:   []string{componentA, componentB},
	})
	if err != nil {
		t.Fatalf("CreateChainRotation: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET started_at = NOW() + INTERVAL '1 minute' WHERE id = $1`, activityID); err != nil {
		t.Fatalf("move activity after rotation start: %v", err)
	}
	if len(group.Members) == 0 {
		t.Fatalf("chain rotation group has no members")
	}
	memberID := group.Members[0].ID

	if err := db.UpdateChainRotationMemberStatsOwnerVerified(ctx, memberID); err != nil {
		t.Fatalf("UpdateChainRotationMemberStatsOwnerVerified first: %v", err)
	}
	var distance float64
	if err := db.Pool.QueryRow(ctx, `SELECT total_distance_m FROM chain_rotation_members WHERE id = $1`, memberID).Scan(&distance); err != nil {
		t.Fatalf("select member distance: %v", err)
	}
	if distance != 10000 {
		t.Fatalf("distance = %v, want 10000", distance)
	}

	if _, err := db.Pool.Exec(ctx, `DELETE FROM activity_gear_assignments WHERE activity_id = $1`, activityID); err != nil {
		t.Fatalf("delete assignment: %v", err)
	}
	if err := db.UpdateChainRotationMemberStatsOwnerVerified(ctx, memberID); err != nil {
		t.Fatalf("UpdateChainRotationMemberStatsOwnerVerified second: %v", err)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT total_distance_m FROM chain_rotation_members WHERE id = $1`, memberID).Scan(&distance); err != nil {
		t.Fatalf("select reset distance: %v", err)
	}
	if distance != 0 {
		t.Fatalf("distance after assignment delete = %v, want 0", distance)
	}
}

// TestUpdateActivitySyncsPrimaryGearAssignment verifies that UpdateActivity
// wires the gear_id field into activity_gear_assignments (primary role) and
// that UpdateGearStats then aggregates the activity's metrics correctly.
func TestUpdateActivitySyncsPrimaryGearAssignment(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Road Bike")
	activityID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, distance_m, moving_time_s, elapsed_time_s, elevation_gain_m, elevation_loss_m, is_group_secondary)
		VALUES ($1, $2, 'cycling', NOW(), 25000, 3600, 4200, 500, 700, false)`,
		activityID, userID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	rawGearID, _ := json.Marshal(gearID)
	if _, err := db.UpdateActivity(ctx, activityID, userID, &model.ActivityUpdate{GearID: rawGearID}); err != nil {
		t.Fatalf("UpdateActivity: %v", err)
	}
	if err := db.UpdateGearStatsOwnerVerified(ctx, gearID); err != nil {
		t.Fatalf("UpdateGearStatsOwnerVerified: %v", err)
	}
	gear, err := db.GetGear(ctx, gearID)
	if err != nil {
		t.Fatalf("GetGear: %v", err)
	}
	if gear.TotalDistanceM != 25000 || gear.TotalElevationLossM != 700 {
		t.Fatalf("gear totals after update = distance %.0f loss %.0f, want 25000/700",
			gear.TotalDistanceM, gear.TotalElevationLossM)
	}
}

func TestMaintenanceRefreshSkipsLegacyRuleWithNoActions(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Downhill Bike")
	insertActivityForUsageTest(t, db, userID, gearID, 1000, 60, 90, 10, 1200)

	ruleID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO automation_rules (id, user_id, name, trigger_event, conditions, actions)
		VALUES ($1, $2, 'Gear descent service', 'on_gear_usage_update',
		        '[{"field":"gear_total_elevation_loss_m","op":"gte","value":1000}]'::jsonb,
		        '[]'::jsonb)`,
		ruleID, userID); err != nil {
		t.Fatalf("insert automation rule: %v", err)
	}

	if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, gearID); err != nil {
		t.Fatalf("RefreshGearAndDependentUsageStatsOwnerVerified: %v", err)
	}

	var count int
	if err := db.Pool.QueryRow(ctx, `
		SELECT count(*)
		FROM gear_rule_action_state
		WHERE rule_id = $1 AND gear_id = $2 AND user_id = $3`, ruleID, gearID, userID).Scan(&count); err != nil {
		t.Fatalf("count gear rule action state: %v", err)
	}
	if count != 0 {
		t.Fatalf("gear rule action state count = %d, want 0", count)
	}
	var timesApplied int
	if err := db.Pool.QueryRow(ctx, `SELECT times_applied FROM automation_rules WHERE id = $1`, ruleID).Scan(&timesApplied); err != nil {
		t.Fatalf("select times_applied: %v", err)
	}
	if timesApplied != 0 {
		t.Fatalf("times_applied = %d, want 0", timesApplied)
	}
}

func TestRemoveComponentClosesAssignmentAndKeepsRow(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Bike")
	componentID := insertComponentForUsageTest(t, db, gearID, "Rahmen")
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO component_assignments (component_id, gear_id, installed_at)
		VALUES ($1, $2, NOW())`, componentID, gearID); err != nil {
		t.Fatalf("insert assignment: %v", err)
	}
	if err := db.RemoveComponent(ctx, componentID); err != nil {
		t.Fatalf("RemoveComponent: %v", err)
	}
	var status string
	var removedAtSet bool
	if err := db.Pool.QueryRow(ctx, `
		SELECT status, removed_at IS NOT NULL
		FROM gear_components
		WHERE id = $1`, componentID).Scan(&status, &removedAtSet); err != nil {
		t.Fatalf("select component: %v", err)
	}
	if status != "stored" || !removedAtSet {
		t.Fatalf("component status/removed = %s/%v, want stored/true", status, removedAtSet)
	}
	var activeAssignments int
	if err := db.Pool.QueryRow(ctx, `
		SELECT count(*)
		FROM component_assignments
		WHERE component_id = $1 AND removed_at IS NULL`, componentID).Scan(&activeAssignments); err != nil {
		t.Fatalf("count active assignments: %v", err)
	}
	if activeAssignments != 0 {
		t.Fatalf("active assignments = %d, want 0", activeAssignments)
	}
}

func TestUpdateComponentStatusTransitions(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "MTB")
	componentID := insertComponentForUsageTest(t, db, gearID, "Gabel")

	// Insert an open assignment.
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO component_assignments (component_id, gear_id, installed_at)
		VALUES ($1, $2, NOW())`, componentID, gearID); err != nil {
		t.Fatalf("insert assignment: %v", err)
	}

	// Transition active → stored: should close open assignment.
	if err := db.UpdateComponentStatus(ctx, componentID, userID, "stored"); err != nil {
		t.Fatalf("UpdateComponentStatus stored: %v", err)
	}
	var status string
	var isRetired bool
	if err := db.Pool.QueryRow(ctx,
		`SELECT status, is_retired FROM gear_components WHERE id = $1`, componentID,
	).Scan(&status, &isRetired); err != nil {
		t.Fatalf("select stored: %v", err)
	}
	if status != "stored" {
		t.Fatalf("status = %s, want stored", status)
	}
	if isRetired {
		t.Fatalf("is_retired = true after stored transition, want false")
	}
	var openAfterStored int
	if err := db.Pool.QueryRow(ctx,
		`SELECT count(*) FROM component_assignments WHERE component_id = $1 AND removed_at IS NULL`, componentID,
	).Scan(&openAfterStored); err != nil {
		t.Fatalf("count open after stored: %v", err)
	}
	if openAfterStored != 0 {
		t.Fatalf("open assignments after stored = %d, want 0", openAfterStored)
	}

	// Transition stored → active: reopen assignment (no open one existed).
	if err := db.UpdateComponentStatus(ctx, componentID, userID, "active"); err != nil {
		t.Fatalf("UpdateComponentStatus active: %v", err)
	}
	if err := db.Pool.QueryRow(ctx,
		`SELECT status, is_retired FROM gear_components WHERE id = $1`, componentID,
	).Scan(&status, &isRetired); err != nil {
		t.Fatalf("select active: %v", err)
	}
	if status != "active" {
		t.Fatalf("status = %s, want active", status)
	}
	if isRetired {
		t.Fatalf("is_retired = true after active transition, want false")
	}

	// Transition active → retired: is_retired flipped.
	if err := db.UpdateComponentStatus(ctx, componentID, userID, "retired"); err != nil {
		t.Fatalf("UpdateComponentStatus retired: %v", err)
	}
	if err := db.Pool.QueryRow(ctx,
		`SELECT status, is_retired FROM gear_components WHERE id = $1`, componentID,
	).Scan(&status, &isRetired); err != nil {
		t.Fatalf("select retired: %v", err)
	}
	if status != "retired" {
		t.Fatalf("status = %s, want retired", status)
	}
	if !isRetired {
		t.Fatalf("is_retired = false after retired transition, want true")
	}

	// Invalid status must be rejected.
	if err := db.UpdateComponentStatus(ctx, componentID, userID, "broken"); err == nil {
		t.Fatal("UpdateComponentStatus with invalid status should return error")
	}
}

func TestUpdateChainRotationPersistsMetricInterval(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Downhill Bike")
	componentA := insertComponentForUsageTest(t, db, gearID, "Kette A")
	componentB := insertComponentForUsageTest(t, db, gearID, "Kette B")
	km := 500.0
	group, err := db.CreateChainRotation(ctx, userID, gearID, &ChainRotationGroupCreate{
		Name:           "Kettenrotation",
		SwapIntervalKM: &km,
		ComponentIDs:   []string{componentA, componentB},
	})
	if err != nil {
		t.Fatalf("CreateChainRotation: %v", err)
	}

	metric := "elevation_loss_m"
	value := 12000.0
	if err := db.UpdateChainRotation(ctx, group.ID, nil, nil, nil, &metric, &value); err != nil {
		t.Fatalf("UpdateChainRotation: %v", err)
	}
	updated, err := db.GetChainRotation(ctx, gearID)
	if err != nil {
		t.Fatalf("GetChainRotation: %v", err)
	}
	if updated.SwapIntervalKM != nil {
		t.Errorf("expected the previous distance interval to be cleared, got %v", *updated.SwapIntervalKM)
	}
	if updated.SwapIntervalMetricKey == nil || *updated.SwapIntervalMetricKey != metric {
		t.Fatalf("metric = %#v, want %s", updated.SwapIntervalMetricKey, metric)
	}
	if updated.SwapIntervalValue == nil || *updated.SwapIntervalValue != value {
		t.Fatalf("value = %#v, want %v", updated.SwapIntervalValue, value)
	}
}

// TestUpdateChainRotationRenamesGroup verifies that UpdateChainRotation rewrites
// the name column when a non-nil name is supplied, and leaves it untouched when
// name is nil.
func TestUpdateChainRotationRenamesGroup(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Enduro Bike")
	compA := insertComponentForUsageTest(t, db, gearID, "Kette A")
	compB := insertComponentForUsageTest(t, db, gearID, "Kette B")
	group, err := db.CreateChainRotation(ctx, userID, gearID, &ChainRotationGroupCreate{
		Name:         "Original",
		ComponentIDs: []string{compA, compB},
	})
	if err != nil {
		t.Fatalf("CreateChainRotation: %v", err)
	}

	// Rename.
	newName := "Renamed"
	if err := db.UpdateChainRotation(ctx, group.ID, &newName, nil, nil, nil, nil); err != nil {
		t.Fatalf("UpdateChainRotation rename: %v", err)
	}
	got, err := db.GetChainRotation(ctx, gearID)
	if err != nil {
		t.Fatalf("GetChainRotation: %v", err)
	}
	if got.Name != "Renamed" {
		t.Fatalf("name = %q, want Renamed", got.Name)
	}

	// nil name must NOT clobber existing name.
	km := 750.0
	if err := db.UpdateChainRotation(ctx, group.ID, nil, &km, nil, nil, nil); err != nil {
		t.Fatalf("UpdateChainRotation intervals only: %v", err)
	}
	got, err = db.GetChainRotation(ctx, gearID)
	if err != nil {
		t.Fatalf("GetChainRotation after interval update: %v", err)
	}
	if got.Name != "Renamed" {
		t.Fatalf("name = %q after nil-name update, want Renamed (unchanged)", got.Name)
	}
	if got.SwapIntervalKM == nil || *got.SwapIntervalKM != km {
		t.Fatalf("swap_interval_km = %v, want %v", got.SwapIntervalKM, km)
	}
}

// TestChainRotationMemberAnalyticsColumns verifies that UpdateChainRotationMemberStats
// populates all per-member analytics columns added in migration 000355:
// total_elevation_loss_m, total_moving_time_s, total_time_s, total_activities.
// Also verifies that GetChainRotation reads them back correctly via listChainMembers.
func TestChainRotationMemberAnalyticsColumns(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Trail Bike")
	componentA := insertComponentForUsageTest(t, db, gearID, "Kette A")
	componentB := insertComponentForUsageTest(t, db, gearID, "Kette B")
	// Set installed_at in the past so the activity (started_at = now-1h) is counted.
	if _, err := db.Pool.Exec(ctx, `UPDATE gear_components SET installed_at = NOW() - INTERVAL '2 hours' WHERE id IN ($1, $2)`, componentA, componentB); err != nil {
		t.Fatalf("update component install time: %v", err)
	}
	// Insert activity with known metrics.
	activityID := insertActivityForUsageTest(t, db, userID, gearID, 20000, 3600, 4500, 500, 800)
	km := 500.0
	group, err := db.CreateChainRotation(ctx, userID, gearID, &ChainRotationGroupCreate{
		Name:           "Kettenrotation",
		SwapIntervalKM: &km,
		ComponentIDs:   []string{componentA, componentB},
	})
	if err != nil {
		t.Fatalf("CreateChainRotation: %v", err)
	}
	// Move activity to after the group's created_at so it is counted.
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET started_at = NOW() + INTERVAL '1 minute' WHERE id = $1`, activityID); err != nil {
		t.Fatalf("move activity after rotation start: %v", err)
	}
	if len(group.Members) == 0 {
		t.Fatalf("chain rotation group has no members")
	}
	memberID := group.Members[0].ID

	if err := db.UpdateChainRotationMemberStatsOwnerVerified(ctx, memberID); err != nil {
		t.Fatalf("UpdateChainRotationMemberStatsOwnerVerified: %v", err)
	}

	// Read back through GetChainRotation to exercise listChainMembers SELECT.
	updated, err := db.GetChainRotation(ctx, gearID)
	if err != nil {
		t.Fatalf("GetChainRotation: %v", err)
	}
	if len(updated.Members) == 0 {
		t.Fatalf("no members returned")
	}
	active := updated.Members[0]
	if active.TotalDistanceM != 20000 {
		t.Fatalf("TotalDistanceM = %v, want 20000", active.TotalDistanceM)
	}
	if active.TotalElevationLossM != 800 {
		t.Fatalf("TotalElevationLossM = %v, want 800", active.TotalElevationLossM)
	}
	if active.TotalMovingTimeS != 3600 {
		t.Fatalf("TotalMovingTimeS = %d, want 3600", active.TotalMovingTimeS)
	}
	if active.TotalTimeS != 4500 {
		t.Fatalf("TotalTimeS = %d, want 4500", active.TotalTimeS)
	}
	if active.TotalActivities != 1 {
		t.Fatalf("TotalActivities = %d, want 1", active.TotalActivities)
	}
}

// setComponentUsageForUsageTest directly sets total_elevation_loss_m on a
// gear_components row so tests can exercise threshold logic without running
// the full activity-ingestion pipeline.
func setComponentUsageForUsageTest(t *testing.T, db *DB, componentID string, lossM float64) {
	t.Helper()
	_, err := db.Pool.Exec(context.Background(), `
		UPDATE gear_components
		SET total_elevation_loss_m = $2
		WHERE id = $1`, componentID, lossM)
	if err != nil {
		t.Fatalf("set component usage: %v", err)
	}
}

func setComponentMetricUsageForUsageTest(t *testing.T, db *DB, componentID string, distanceM, movingS, elapsedS, gainM, lossM float64, activities int) {
	t.Helper()
	_, err := db.Pool.Exec(context.Background(), `
		UPDATE gear_components
		SET total_distance_m = $2,
		    total_moving_time_s = $3,
		    total_time_s = $4,
		    total_elevation_gain_m = $5,
		    total_elevation_loss_m = $6,
		    total_activities = $7
		WHERE id = $1`, componentID, distanceM, int64(movingS), int64(elapsedS), gainM, lossM, activities)
	if err != nil {
		t.Fatalf("set component metric usage: %v", err)
	}
}

// insertServiceIntervalForUsageTest inserts a gear_service_intervals row with
// interval_type = metricKey (e.g. "elevation_loss_m") and the given threshold.
func insertServiceIntervalForUsageTest(t *testing.T, db *DB, componentID, metricKey string, value float64) {
	t.Helper()
	_, err := db.Pool.Exec(context.Background(), `
		INSERT INTO gear_service_intervals (component_id, name, interval_type, metric_key, interval_value)
		VALUES ($1, 'Kantenservice', $2, $2, $3)`, componentID, metricKey, value)
	if err != nil {
		t.Fatalf("insert service interval: %v", err)
	}
}

// TestMaintenanceAlertsCanUseElevationLoss verifies that GetMaintenanceAlerts
// correctly evaluates an elevation_loss_m service interval against the
// component's total_elevation_loss_m column.
func TestMaintenanceAlertsCanUseElevationLoss(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Ski")
	componentID := insertComponentForUsageTest(t, db, gearID, "Kante")
	setComponentUsageForUsageTest(t, db, componentID, 51000)
	insertServiceIntervalForUsageTest(t, db, componentID, "elevation_loss_m", 50000)

	alerts, err := db.GetMaintenanceAlerts(ctx, userID, "")
	if err != nil {
		t.Fatalf("GetMaintenanceAlerts: %v", err)
	}
	if len(alerts) != 1 || !alerts[0].IsOverdue || alerts[0].CurrentValue != 51000 {
		t.Fatalf("unexpected alerts: %#v", alerts)
	}
}

func TestMaintenanceAlertsFilterLowProgressAndSupportAllServiceMetrics(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Service Bike")
	componentID := insertComponentForUsageTest(t, db, gearID, "Service Component")
	setComponentMetricUsageForUsageTest(t, db, componentID, 450000, 36000, 40000, 9000, 1200, 9)

	insertServiceIntervalForUsageTest(t, db, componentID, "distance_m", 500000)      // 90%, visible
	insertServiceIntervalForUsageTest(t, db, componentID, "moving_time_s", 72000)    // 50%, hidden
	insertServiceIntervalForUsageTest(t, db, componentID, "elevation_gain_m", 10000) // 90%, visible
	insertServiceIntervalForUsageTest(t, db, componentID, "activity_count", 10)      // 90%, visible
	insertServiceIntervalForUsageTest(t, db, componentID, "elevation_loss_m", 50000) // below 90%, hidden

	alerts, err := db.GetMaintenanceAlerts(ctx, userID, "")
	if err != nil {
		t.Fatalf("GetMaintenanceAlerts: %v", err)
	}
	if len(alerts) != 3 {
		t.Fatalf("alerts len = %d, want 3: %#v", len(alerts), alerts)
	}
	got := map[string]float64{}
	for _, alert := range alerts {
		if alert.IsOverdue {
			t.Fatalf("alert %q unexpectedly overdue", alert.IntervalType)
		}
		got[alert.IntervalType] = alert.CurrentValue
		if alert.IntervalID == "" {
			t.Fatalf("alert interval id is empty: %#v", alert)
		}
	}
	if got["distance_m"] != 450000 {
		t.Fatalf("distance alert = %v, want 450000", got["distance_m"])
	}
	if got["elevation_gain_m"] != 9000 {
		t.Fatalf("gain alert = %v, want 9000", got["elevation_gain_m"])
	}
	if got["activity_count"] != 9 {
		t.Fatalf("activity alert = %v, want 9", got["activity_count"])
	}
	if _, ok := got["moving_time_s"]; ok {
		t.Fatalf("moving_time_s below-threshold alert was returned: %#v", alerts)
	}
}

func TestMaintenanceAlertsFiltersByScopeAndAvoidsGlobalLimitStarvation(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)

	bikeID := insertGearForUsageTest(t, db, userID, "Trail Bike")
	bikeComp := insertComponentForUsageTest(t, db, bikeID, "Drivetrain")
	setComponentMetricUsageForUsageTest(t, db, bikeComp, 1_000_000, 0, 0, 0, 0, 0)
	for range 21 {
		insertServiceIntervalForUsageTest(t, db, bikeComp, "distance_m", 100_000) // ratio 10.0, overdue
	}

	activeShoeID := uuid.NewString()
	storedShoeID := uuid.NewString()
	retiredShoeID := uuid.NewString()
	for _, item := range []struct {
		id, name, status string
	}{
		{activeShoeID, "Daily Trainer", "active"},
		{storedShoeID, "Stored Runner", "stored"},
		{retiredShoeID, "Retired Runner", "retired"},
	} {
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO gear (id, user_id, name, type, scope, status)
			VALUES ($1, $2, $3, 'shoes.running', 'shoes', $4)`,
			item.id, userID, item.name, item.status); err != nil {
			t.Fatalf("insert shoe %s: %v", item.name, err)
		}
		id := item.id
		t.Cleanup(func() {
			_, _ = db.Pool.Exec(context.Background(), `DELETE FROM gear WHERE id = $1`, id)
		})
	}

	activeShoeComp := insertComponentForUsageTest(t, db, activeShoeID, "Outsole")
	setComponentMetricUsageForUsageTest(t, db, activeShoeComp, 460_000, 0, 0, 0, 0, 0)
	insertServiceIntervalForUsageTest(t, db, activeShoeComp, "distance_m", 500_000) // 92% due_soon

	storedShoeComp := insertComponentForUsageTest(t, db, storedShoeID, "Midsole")
	setComponentMetricUsageForUsageTest(t, db, storedShoeComp, 550_000, 0, 0, 0, 0, 0)
	insertServiceIntervalForUsageTest(t, db, storedShoeComp, "distance_m", 500_000) // ratio 1.1, overdue

	retiredShoeComp := insertComponentForUsageTest(t, db, retiredShoeID, "Upper")
	setComponentMetricUsageForUsageTest(t, db, retiredShoeComp, 900_000, 0, 0, 0, 0, 0)
	insertServiceIntervalForUsageTest(t, db, retiredShoeComp, "distance_m", 500_000) // retired gear must be excluded

	globalAlerts, err := db.GetMaintenanceAlerts(ctx, userID, "")
	if err != nil {
		t.Fatalf("GetMaintenanceAlerts global: %v", err)
	}
	if len(globalAlerts) != 20 {
		t.Fatalf("global alerts len = %d, want 20", len(globalAlerts))
	}
	for _, a := range globalAlerts {
		if a.GearID != bikeID {
			t.Fatalf("expected global top-20 to be filled by high-ratio bike alerts, got gear %s", a.GearID)
		}
	}

	shoeAlerts, err := db.GetMaintenanceAlerts(ctx, userID, "shoes")
	if err != nil {
		t.Fatalf("GetMaintenanceAlerts shoes: %v", err)
	}
	if len(shoeAlerts) != 2 {
		t.Fatalf("shoe alerts len = %d, want 2 (active + stored): %#v", len(shoeAlerts), shoeAlerts)
	}
	if shoeAlerts[0].GearID != storedShoeID || !shoeAlerts[0].IsOverdue {
		t.Fatalf("shoeAlerts[0] = %#v, want overdue stored shoe first", shoeAlerts[0])
	}
	if shoeAlerts[1].GearID != activeShoeID || shoeAlerts[1].IsOverdue {
		t.Fatalf("shoeAlerts[1] = %#v, want due_soon active shoe second", shoeAlerts[1])
	}

	winterAlerts, err := db.GetMaintenanceAlerts(ctx, userID, "winter")
	if err != nil {
		t.Fatalf("GetMaintenanceAlerts winter: %v", err)
	}
	if winterAlerts == nil || len(winterAlerts) != 0 {
		t.Fatalf("winter alerts = %#v, want empty non-nil slice", winterAlerts)
	}
}

// TestGearUsageRuleFailsafeOnMalformedConditions verifies that a malformed
// rule does not abort RefreshGearUsageForActivityMetricChange. The gear stats
// must still be updated and the function must return nil.
func TestGearUsageRuleFailsafeOnMalformedConditions(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Downhill Bike")
	activityID := insertActivityForUsageTest(t, db, userID, gearID, 5000, 600, 900, 100, 800)

	// Insert a rule with deliberately malformed conditions JSON.
	ruleID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO automation_rules (id, user_id, name, trigger_event, conditions, actions)
		VALUES ($1, $2, 'Malformed rule', 'on_gear_usage_update',
		        '{"invalid":"shape"}'::jsonb,
		        '[]'::jsonb)`,
		ruleID, userID); err != nil {
		t.Fatalf("insert malformed rule: %v", err)
	}

	impacted, err := db.RefreshGearUsageForActivityMetricChange(ctx, activityID, userID)
	if err != nil {
		t.Fatalf("RefreshGearUsageForActivityMetricChange returned error: %v", err)
	}
	if len(impacted) == 0 {
		t.Fatal("expected at least one impacted gear")
	}

	// Gear stats must still be updated.
	gear, err := db.GetGear(ctx, gearID)
	if err != nil {
		t.Fatalf("GetGear: %v", err)
	}
	if gear.TotalDistanceM != 5000 {
		t.Fatalf("gear TotalDistanceM = %.0f, want 5000", gear.TotalDistanceM)
	}

}

// TestRefreshDirectGearUsageFastPath verifies that a user with no
// on_gear_usage_update rules returns nil without performing any rule evaluation.
func TestRefreshDirectGearUsageFastPath(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Road Bike")

	// No automation rules for this user.
	if err := db.RefreshDirectGearUsage(ctx, userID, []string{gearID}); err != nil {
		t.Fatalf("RefreshDirectGearUsage with no rules: %v", err)
	}
}

// TestUpdateComponentStatusReactivationClearsRemovedAt verifies that
// transitioning a component from retired → active clears removed_at.
func TestUpdateComponentStatusReactivationClearsRemovedAt(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "MTB")
	componentID := insertComponentForUsageTest(t, db, gearID, "Federgabel")

	// Retire the component first.
	if err := db.UpdateComponentStatus(ctx, componentID, userID, "retired"); err != nil {
		t.Fatalf("UpdateComponentStatus retired: %v", err)
	}
	var removedAtAfterRetire *string
	var isRetiredAfterRetire bool
	if err := db.Pool.QueryRow(ctx,
		`SELECT removed_at::text, is_retired FROM gear_components WHERE id = $1`, componentID,
	).Scan(&removedAtAfterRetire, &isRetiredAfterRetire); err != nil {
		t.Fatalf("select retired: %v", err)
	}
	if removedAtAfterRetire == nil {
		t.Fatal("removed_at IS NULL after retire, want non-null")
	}
	if !isRetiredAfterRetire {
		t.Fatal("is_retired = false after retire, want true")
	}

	// Reactivate.
	if err := db.UpdateComponentStatus(ctx, componentID, userID, "active"); err != nil {
		t.Fatalf("UpdateComponentStatus active: %v", err)
	}
	var removedAtAfterActive *string
	var isRetiredAfterActive bool
	if err := db.Pool.QueryRow(ctx,
		`SELECT removed_at::text, is_retired FROM gear_components WHERE id = $1`, componentID,
	).Scan(&removedAtAfterActive, &isRetiredAfterActive); err != nil {
		t.Fatalf("select active: %v", err)
	}
	if removedAtAfterActive != nil {
		t.Fatalf("removed_at = %v after reactivation, want NULL", *removedAtAfterActive)
	}
	if isRetiredAfterActive {
		t.Fatal("is_retired = true after reactivation, want false")
	}
}

// TestUpdateComponentStatusReactivationOpensAssignment verifies the full
// retire → reactivate flow:
//   - retiring closes the open component_assignments row,
//   - reactivating clears removed_at AND opens a fresh assignment row,
//   - exactly one open assignment exists afterwards (idempotent on repeat).
func TestUpdateComponentStatusReactivationOpensAssignment(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Trail Bike")
	componentID := insertComponentForUsageTest(t, db, gearID, "Schaltwerk")

	// Seed an open assignment so the initial state mirrors production
	// (every active component has at least one open assignment row).
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO component_assignments (component_id, gear_id, installed_at)
		VALUES ($1, $2, NOW() - INTERVAL '1 hour')`, componentID, gearID); err != nil {
		t.Fatalf("seed initial assignment: %v", err)
	}

	// Retire closes the open assignment.
	if err := db.UpdateComponentStatus(ctx, componentID, userID, "retired"); err != nil {
		t.Fatalf("UpdateComponentStatus retired: %v", err)
	}
	var openAfterRetire int
	if err := db.Pool.QueryRow(ctx,
		`SELECT count(*) FROM component_assignments WHERE component_id = $1 AND removed_at IS NULL`, componentID,
	).Scan(&openAfterRetire); err != nil {
		t.Fatalf("count open after retire: %v", err)
	}
	if openAfterRetire != 0 {
		t.Fatalf("open assignments after retire = %d, want 0", openAfterRetire)
	}

	reactivationStart := time.Now()

	// Reactivate.
	if err := db.UpdateComponentStatus(ctx, componentID, userID, "active"); err != nil {
		t.Fatalf("UpdateComponentStatus active: %v", err)
	}

	// Component row: status=active, removed_at=NULL.
	var status string
	var removedAt *string
	if err := db.Pool.QueryRow(ctx,
		`SELECT status, removed_at::text FROM gear_components WHERE id = $1`, componentID,
	).Scan(&status, &removedAt); err != nil {
		t.Fatalf("select component after reactivate: %v", err)
	}
	if status != "active" {
		t.Fatalf("status = %s, want active", status)
	}
	if removedAt != nil {
		t.Fatalf("removed_at = %v after reactivate, want NULL", *removedAt)
	}

	// Exactly one open assignment, installed_at >= reactivation timestamp.
	var openCount int
	var installedAt time.Time
	if err := db.Pool.QueryRow(ctx, `
		SELECT count(*) FROM component_assignments
		WHERE component_id = $1 AND removed_at IS NULL`, componentID,
	).Scan(&openCount); err != nil {
		t.Fatalf("count open after reactivate: %v", err)
	}
	if openCount != 1 {
		t.Fatalf("open assignments after reactivate = %d, want 1", openCount)
	}
	if err := db.Pool.QueryRow(ctx, `
		SELECT installed_at FROM component_assignments
		WHERE component_id = $1 AND removed_at IS NULL`, componentID,
	).Scan(&installedAt); err != nil {
		t.Fatalf("select installed_at: %v", err)
	}
	// Allow a small clock-skew tolerance (sub-second).
	if installedAt.Before(reactivationStart.Add(-time.Second)) {
		t.Fatalf("installed_at = %v, want >= %v", installedAt, reactivationStart)
	}

	// Idempotency: reactivating again must NOT open a second row.
	if err := db.UpdateComponentStatus(ctx, componentID, userID, "active"); err != nil {
		t.Fatalf("UpdateComponentStatus active (idempotent): %v", err)
	}
	if err := db.Pool.QueryRow(ctx, `
		SELECT count(*) FROM component_assignments
		WHERE component_id = $1 AND removed_at IS NULL`, componentID,
	).Scan(&openCount); err != nil {
		t.Fatalf("count open after second reactivate: %v", err)
	}
	if openCount != 1 {
		t.Fatalf("open assignments after second reactivate = %d, want 1", openCount)
	}
}

// TestUpdateComponentStatusRejectsForeignUser verifies that UpdateComponentStatus
// refuses to mutate a component that doesn't belong to the supplied userID.
func TestUpdateComponentStatusRejectsForeignUser(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	ownerID := insertTestUser(t, db)
	intruderID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, ownerID, "Owner Bike")
	componentID := insertComponentForUsageTest(t, db, gearID, "Sattel")

	if err := db.UpdateComponentStatus(ctx, componentID, intruderID, "stored"); err == nil {
		t.Fatal("UpdateComponentStatus with foreign user must fail, got nil")
	}

	// Component row must be untouched.
	var status string
	if err := db.Pool.QueryRow(ctx,
		`SELECT status FROM gear_components WHERE id = $1`, componentID,
	).Scan(&status); err != nil {
		t.Fatalf("select component: %v", err)
	}
	if status != "active" {
		t.Fatalf("status = %s after rejected update, want active", status)
	}
}

// TestGetComponentHistoryRoundTripsAttributes verifies that GetComponentHistory
// returns the attributes JSONB column written into a component_assignments row.
func TestGetComponentHistoryRoundTripsAttributes(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := context.Background()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Gravel Bike")
	componentID := insertComponentForUsageTest(t, db, gearID, "Kette")

	// Insert an assignment with a non-empty attributes blob.
	assignmentID := uuid.NewString()
	attrs := map[string]any{"reason": "swap", "mileage": 1234.5}
	attrsJSON, err := json.Marshal(attrs)
	if err != nil {
		t.Fatalf("marshal attributes: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO component_assignments (id, component_id, gear_id, installed_at, attributes)
		VALUES ($1, $2, $3, NOW() - INTERVAL '1 day', $4)`,
		assignmentID, componentID, gearID, attrsJSON); err != nil {
		t.Fatalf("insert component assignment: %v", err)
	}

	history, err := db.GetComponentHistoryOwnerVerified(ctx, componentID)
	if err != nil {
		t.Fatalf("GetComponentHistory: %v", err)
	}
	if len(history) == 0 {
		t.Fatal("expected at least one history entry")
	}
	got := history[0].Attributes
	if got["reason"] != "swap" {
		t.Fatalf("attributes[reason] = %v, want swap", got["reason"])
	}
}

func TestMaintenanceIntervalProgress(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	user := insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, user, "Bike")
	component := insertComponentForUsageTest(t, db, gear, "Drive")
	setComponentMetricUsageForUsageTest(t, db, component, 125, 120, 110, 150, 100, 99)
	ctx := t.Context()
	if _, err := db.Pool.Exec(ctx, `
		UPDATE gear_components SET installed_at = now() - interval '2400 hours' WHERE id = $1`, component); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO gear_service_intervals (component_id, name, interval_type, metric_key, interval_value, last_service_metric_value, last_service_at)
		SELECT $1, name, metric, metric, threshold, baseline, serviced FROM (VALUES
			('exact', 'distance_m', 100::float8, 25::float8, NULL::timestamptz),
			('just below', 'moving_time_s', 100, 20.001, NULL),
			('soon', 'elapsed_time_s', 100, 20, NULL),
			('not yet', 'elevation_gain_m', 100, 60.001, NULL),
			('clamped', 'elevation_loss_m', 100, 101, NULL),
			('activities', 'activity_count', 100, NULL, NULL),
			('from install', 'elapsed_days', 100, NULL, NULL),
			('from service', 'elapsed_days', 100, NULL, now() - interval '2160 hours'),
			('zero', 'distance_m', 0, NULL, NULL),
			('negative', 'distance_m', -1, NULL, NULL),
			('invalid', 'distance_m', 'NaN', NULL, NULL),
			('infinite', 'distance_m', 'Infinity', NULL, NULL)
		) f(name, metric, threshold, baseline, serviced)`, component); err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		status, unit string
		value        float64
	}{
		"exact": {"overdue", "m", 100}, "just below": {"due_soon", "s", 99.999},
		"soon": {"due_soon", "s", 90}, "not yet": {"ok", "m", 89.999},
		"clamped": {"ok", "m", 0}, "activities": {"due_soon", "count", 99},
		"from install": {"overdue", "days", 100}, "from service": {"due_soon", "days", 90},
		"zero": {"unknown", "m", 125}, "negative": {"unknown", "m", 125},
		"invalid": {"unknown", "m", 125}, "infinite": {"unknown", "m", 125},
	}
	p, err := GetGearMaintenance(ctx, db.Pool, user, GearMaintenanceFilter{ComponentID: component}, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if p.Overdue != 2 || p.DueSoon != 4 || p.Unknown != 4 || p.OK != 2 || p.IntervalsTotal != len(want) || len(p.Components) != 1 {
		t.Fatalf("unexpected page: %+v", p)
	}
	alerts, err := db.GetMaintenanceAlerts(ctx, user, "")
	if err != nil || len(alerts) != 6 {
		t.Fatalf("alerts = %v err = %v", alerts, err)
	}
	byID := map[string]bool{}
	for _, a := range alerts {
		byID[a.IntervalID] = a.IsOverdue
	}
	priority := map[string]int{"overdue": 1, "due_soon": 2, "unknown": 3, "ok": 4}
	prev := 0
	for _, r := range p.Components[0].Intervals {
		name := r["interval_name"].(string)
		w, ok := want[name]
		if !ok || r["unit"] != w.unit || r["due_status"] != w.status || priority[w.status] < prev ||
			math.Abs(r["current_value"].(float64)-w.value) > 0.001 {
			t.Errorf("unexpected detail %v, want %+v", r, w)
		}
		if w.status == "unknown" && (r["threshold_value"] != nil || r["due_ratio"] != nil) {
			t.Errorf("invalid threshold = %v", r)
		}
		overdue, visible := byID[r["interval_id"].(string)]
		if visible != (w.status == "overdue" || w.status == "due_soon") || overdue != (w.status == "overdue") {
			t.Errorf("dashboard mismatch for %v", r)
		}
		prev = priority[w.status]
		delete(want, name)
	}
	if len(want) != 0 {
		t.Fatalf("missing intervals: %v", want)
	}
	if _, err := db.Pool.Exec(ctx, `
		UPDATE gear_components SET installed_at = NULL, total_distance_m = NULL WHERE id = $1`, component); err != nil {
		t.Fatal(err)
	}
	p, err = GetGearMaintenance(ctx, db.Pool, user, GearMaintenanceFilter{ComponentID: component}, 1, 0, 0)
	if err != nil || p.Unknown != 6 || p.Overdue != 0 {
		t.Fatalf("after losing baselines: %+v, %v", p, err)
	}
	for _, r := range p.Components[0].Intervals {
		if (r["interval_name"] == "from install" || r["interval_name"] == "exact") && r["current_value"] != nil {
			t.Fatalf("missing reading replaced: %v", r)
		}
	}
}

// Compare transport size at a fixed page size. Timing is diagnostic only,
// as plans and cache state differ across installations.
func TestMaintenancePageQueryPlan(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t), ReadonlyPool: testdb.OpenReadonly(t)}
	user := insertTestUser(t, db)
	smallBytes := 0
	for _, n := range []int{3, 250} {
		gear := insertGearForUsageTest(t, db, user, "Test")
		perComponent := 2
		if n > 3 {
			perComponent = 24
		}
		for i, q := range []string{
			`INSERT INTO gear_components (gear_id,name,type,total_distance_m)
			 SELECT $1,'Test','chain',125 FROM generate_series(1,$2::integer)`,
			`INSERT INTO gear_service_intervals (component_id,name,metric_key,interval_type,interval_value)
			 SELECT c.id,'Test','distance_m','distance_m',100 FROM gear_components c
			 CROSS JOIN generate_series(1,$2::integer) WHERE c.gear_id=$1`,
			`INSERT INTO gear_service_events (component_id, performed_at)
			 SELECT c.id,now() FROM gear_components c
			 CROSS JOIN generate_series(1,$2::integer) WHERE c.gear_id=$1`,
		} {
			amount := perComponent
			if i == 0 {
				amount = n
			}
			if _, err := db.Pool.Exec(ctx, q, gear, amount); err != nil {
				t.Fatal(err)
			}
		}
		filter := GearMaintenanceFilter{GearID: gear}
		page, err := GetGearMaintenance(ctx, db.ReadonlyPool, user, filter, 3, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if page.ComponentsTotal != n || len(page.Components) != 3 || page.IntervalsTotal != page.ComponentsTotal*perComponent {
			t.Fatalf("unexpected page %+v", page)
		}
		for _, c := range page.Components {
			if len(c.Intervals) != 2 || c.IntervalCount != perComponent || c.ServiceCount != int64(perComponent) {
				t.Fatalf("unexpected component %+v", c)
			}
		}
		err = withMaintenanceReader(ctx, db.ReadonlyPool, user, func(tx pgx.Tx) error {
			args := filter.args(user)
			args["page_limit"], args["page_offset"], args["interval_limit"], args["interval_offset"] = 3, 0, 2, 0
			var plan []struct {
				Root struct {
					Node string  `json:"Node Type"`
					Rows float64 `json:"Actual Rows"`
					Hit  int     `json:"Shared Hit Blocks"`
				} `json:"Plan"`
				Millis float64 `json:"Execution Time"`
			}
			if err := tx.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+maintenancePageSQL, args).Scan(&plan); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, maintenancePageSQL, args)
			if err != nil {
				return err
			}
			defer rows.Close()
			size := 0
			for rows.Next() {
				for _, v := range rows.RawValues() {
					size += len(v)
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if len(plan) != 1 || plan[0].Root.Rows != 1 || size == 0 || (smallBytes != 0 && size > smallBytes*2) {
				t.Fatalf("unexpected plan/transfer: %v, bytes=%d, small=%d", plan, size, smallBytes)
			}
			t.Logf("%d components, %d intervals and events: %s, %.0f row, %d hits, %.3f ms, %d bytes",
				page.ComponentsTotal, page.IntervalsTotal, plan[0].Root.Node, plan[0].Root.Rows, plan[0].Root.Hit, plan[0].Millis, size)
			smallBytes = size
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestGearDeliveryConsentAndUsageChanges(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	owner := insertTestUser(t, db)
	other := insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Test")
	id := uuid.NewString()
	_, err := db.Pool.Exec(ctx, `INSERT INTO automation_rules (id,user_id,name,trigger_event,conditions,actions)
 VALUES ($1,$2,'Usage','on_gear_usage_update',
 '[{"field":"gear_total_activities","op":"gte","value":1}]',
 '[{"action":"notify","params":{"template":"Service due","gear_delivery":true}}]')`, id, owner)
	if err != nil {
		t.Fatal(err)
	}
	refresh := func() {
		insertActivityForUsageTest(t, db, owner, gear, 1000, 60, 90, 10, 20)
		if err := db.RefreshDirectGearUsage(ctx, owner, []string{gear}); err != nil {
			t.Fatal(err)
		}
	}
	assertCounts := func(want int) {
		t.Helper()
		var count, notifications int
		if err := db.Pool.QueryRow(ctx, `SELECT times_applied,(SELECT count(*) FROM notifications WHERE user_id=$2 AND category='rule') FROM automation_rules WHERE id=$1`, id, owner).Scan(&count, &notifications); err != nil || count != want || notifications != want {
			t.Fatalf("applications %d, notifications %d, want %d: %v", count, notifications, want, err)
		}
	}
	refresh()
	assertCounts(0)
	if _, err := db.Pool.Exec(ctx, `UPDATE automation_rules SET actions='[{"action":"notify","params":{"template":"Service due"}}]' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	rule, err := db.GetRule(ctx, id, owner)
	if err != nil {
		t.Fatal(err)
	}
	digest := GearDefinitionDigest(*rule)
	if err := db.SetGearDelivery(ctx, other, id, true, digest); err == nil {
		t.Fatal("other user approved delivery")
	}
	if err := db.SetGearDelivery(ctx, owner, id, true, strings.Repeat("0", 64)); err == nil {
		t.Fatal("stale definition approved")
	}
	if err := db.SetGearDelivery(ctx, owner, id, true, digest); err != nil {
		t.Fatal(err)
	}
	assertCounts(0)
	refresh()
	refresh()
	assertCounts(1)
	if _, err := db.Pool.Exec(ctx, `UPDATE automation_rules SET name='Changed' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE automation_rules SET name='Usage' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	rule, err = db.GetRule(ctx, id, owner)
	if err != nil || rule.DeliveryEnabled {
		t.Fatalf("reverted edit resurrected consent: %v", err)
	}
}

func TestGearImportWaitsForFinalUsageAndClaimsOnce(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	owner := insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Concurrent")
	rule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{Name: "Reminder", TriggerEvent: "on_gear_usage_update",
		Conditions: json.RawMessage(`[{"field":"gear_total_activities","op":"gte","value":1}]`),
		Actions:    json.RawMessage(`[{"action":"webhook","params":{"url":"https://hooks.example.com/test"}}]`)})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.SetGearDelivery(ctx, owner, rule.ID, true, GearDefinitionDigest(*rule)); err != nil {
		t.Fatal(err)
	}
	var attempts int
	db.GearWebhook = func(userID, ruleID, name, id, url string) bool {
		attempts++
		var n int
		if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM gear_rule_action_state WHERE rule_id=$1 AND gear_id=$2 AND user_id=$3`, ruleID, id, userID).Scan(&n); err != nil || n != 1 {
			t.Errorf("delivery before commit: count=%d, %v", n, err)
		}
		return false // A saturated queue cannot cause a replay.
	}
	var ids []string
	for range 2 {
		id := insertActivityForUsageTest(t, db, owner, gear, 1000, 60, 90, 10, 20)
		release, err := db.AcquireActivityPostProcessLock(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if err := db.BeginRuleGearImport(ctx, owner, id, ""); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := db.FinishRuleGearImport(ctx, owner, ids[0], true); err != nil {
		t.Fatal(err)
	}
	if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, gear); err != nil {
		t.Fatal(err)
	}
	if got, err := db.GetGear(ctx, gear); err != nil || got.TotalDistanceM != 0 || attempts != 0 {
		t.Fatalf("intermediate usage published: %+v %v", got, err)
	}
	if err := db.FinishRuleGearImport(ctx, owner, ids[1], true); err != nil {
		t.Fatal(err)
	}
	if got, err := db.GetGear(ctx, gear); err != nil || got.TotalDistanceM != 2000 || attempts != 1 {
		t.Fatalf("missing final usage: %+v attempts=%d %v", got, attempts, err)
	}
	insertActivityForUsageTest(t, db, owner, gear, 1000, 60, 90, 10, 20)
	if err := db.RefreshDirectGearUsage(ctx, owner, []string{gear, gear}); err != nil || attempts != 1 {
		t.Fatalf("replayed delivery: %d attempts %v", attempts, err)
	}
}

func TestGearImportChangesBothTotalsAndProtectsManualAssignment(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	owner := insertTestUser(t, db)
	a, b := insertGearForUsageTest(t, db, owner, "A"), insertGearForUsageTest(t, db, owner, "B")
	id := insertActivityForUsageTest(t, db, owner, a, 1000, 60, 90, 10, 20)
	release, err := db.AcquireActivityPostProcessLock(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	check := func(wantA, wantB float64) {
		t.Helper()
		for gear, want := range map[string]float64{a: wantA, b: wantB} {
			got, err := db.GetGear(ctx, gear)
			if err != nil || got.TotalDistanceM != want {
				t.Fatalf("gear %s: got %+v want %v (%v)", gear, got, want, err)
			}
		}
	}
	if err := db.BeginRuleGearImport(ctx, owner, id, b); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishRuleGearImport(ctx, owner, id, false); err != nil {
		t.Fatal(err)
	}
	check(1000, 0)
	if _, err := db.Pool.Exec(ctx, `UPDATE activity_gear_assignments SET source='import' WHERE user_id=$1 AND activity_id=$2`, owner, id); err != nil {
		t.Fatal(err)
	}
	if err := db.BeginRuleGearImport(ctx, owner, id, b); err != nil {
		t.Fatal(err)
	}
	if err := db.RefreshDirectGearUsage(ctx, owner, []string{a, b}); err != nil {
		t.Fatal(err)
	}
	check(1000, 0)
	if err := db.FinishRuleGearImport(ctx, owner, id, false); err != nil {
		t.Fatal(err)
	}
	check(0, 1000)
}

func TestGearConcurrentCompletionWithDirectAssignment(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	owner := insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Concurrent")
	rule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{Name: "Reminder", TriggerEvent: "on_gear_usage_update",
		Conditions: json.RawMessage(`[{"field":"gear_total_activities","op":"gte","value":1}]`),
		Actions:    json.RawMessage(`[{"action":"notify","params":{"template":"Service"}}]`)})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.SetGearDelivery(ctx, owner, rule.ID, true, GearDefinitionDigest(*rule)); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for range 2 {
		var id string
		if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id,sport_type,started_at,distance_m) VALUES($1,'cycling',now(),1000) RETURNING id::text`, owner).Scan(&id); err != nil {
			t.Fatal(err)
		}
		release, err := db.AcquireActivityPostProcessLock(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if err := db.BeginRuleGearImport(ctx, owner, id, ""); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	impacted, err := SetUserPrimaryGearTx(ctx, db.Pool, owner, gear, ids)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RefreshDirectGearUsage(ctx, owner, impacted); err != nil {
		t.Fatal(err)
	}
	check := func(distance float64, n int) {
		t.Helper()
		var gotDistance float64
		var applied, sent int
		if err := db.Pool.QueryRow(ctx, `SELECT g.total_distance_m,r.times_applied,(SELECT count(*) FROM notifications WHERE user_id=$1 AND category='rule')
  FROM gear g JOIN automation_rules r ON r.user_id=g.user_id WHERE g.user_id=$1 AND g.id=$2 AND r.id=$3`, owner, gear, rule.ID).Scan(&gotDistance, &applied, &sent); err != nil || distance != gotDistance || n != applied || n != sent {
			t.Fatalf("usage %v applications %d notifications %d: %v", gotDistance, applied, sent, err)
		}
	}
	check(0, 0)
	done := make(chan error, len(ids))
	for _, id := range ids {
		go func() { done <- db.FinishRuleGearImport(ctx, owner, id, true) }()
	}
	for range ids {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	check(2000, 1)
	if _, err := db.Pool.Exec(ctx, `UPDATE gear_rule_action_state SET last_signature='old' WHERE user_id=$1 AND rule_id=$2`, owner, rule.ID); err != nil {
		t.Fatal(err)
	}
	insertActivityForUsageTest(t, db, owner, gear, 1000, 60, 90, 10, 20)
	if err := db.RefreshDirectGearUsage(ctx, owner, impacted); err != nil {
		t.Fatal(err)
	}
	check(3000, 1)
}

func TestGearDeliveryRollbackAndBranchChange(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	owner := insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Branch change")
	rule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{Name: "Reminder", TriggerEvent: "on_gear_usage_update",
		Branches: json.RawMessage(`[{"type":"if","condition_groups":[{"conditions":[{"field":"gear_total_activities","op":"gte","value":2}]}],"actions":[{"action":"notify","params":{"template":"Second"}}]},{"type":"else","actions":[{"action":"notify","params":{"template":"First"}}]}]`)})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.SetGearDelivery(ctx, owner, rule.ID, true, GearDefinitionDigest(*rule)); err != nil {
		t.Fatal(err)
	}
	// Force the final counter update to fail after inserting the notification.
	setCount := func(n int) {
		if _, err := db.Pool.Exec(ctx, "UPDATE automation_rules SET times_applied=$1 WHERE id=$2", n, rule.ID); err != nil {
			t.Fatal(err)
		}
	}
	setCount(2147483647)
	insertActivityForUsageTest(t, db, owner, gear, 1000, 60, 90, 10, 20)
	if err := db.RefreshDirectGearUsage(ctx, owner, []string{gear}); err == nil {
		t.Fatal("counter overflow did not abort delivery")
	}
	var dirty bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM notifications WHERE user_id=$1 AND category='rule')
 OR EXISTS(SELECT FROM gear_rule_action_state WHERE rule_id=$2)
 OR EXISTS(SELECT FROM gear WHERE id=$3 AND total_activities<>0)`, owner, rule.ID, gear).Scan(&dirty); err != nil || dirty {
		t.Fatalf("rollback: %v %v", dirty, err)
	}
	setCount(0)
	for n := 1; n <= 3; n++ {
		if n > 1 {
			insertActivityForUsageTest(t, db, owner, gear, 1000, 60, 90, 10, 20)
		}
		if err := db.RefreshDirectGearUsage(ctx, owner, []string{gear}); err != nil {
			t.Fatal(err)
		}
		var sent int
		if err := db.Pool.QueryRow(ctx, "SELECT count(*) FROM notifications WHERE user_id=$1 AND category='rule'", owner).Scan(&sent); err != nil || sent != min(n, 2) {
			t.Fatalf("branch %d: sent %d: %v", n, sent, err)
		}
	}
}

func TestGearImportLostWorkerReleasesUsageWithoutDelivery(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	owner := insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Recovery")
	id := insertActivityForUsageTest(t, db, owner, gear, 1000, 60, 90, 10, 20)
	rule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{Name: "Reminder", TriggerEvent: "on_gear_usage_update",
		Conditions: json.RawMessage(`[{"field":"gear_total_activities","op":"gte","value":1}]`),
		Actions:    json.RawMessage(`[{"action":"notify","params":{"template":"Service"}}]`)})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.SetGearDelivery(ctx, owner, rule.ID, true, GearDefinitionDigest(*rule)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET import_pending_hash='unfinished' WHERE user_id=$1 AND id=$2`, owner, id); err != nil {
		t.Fatal(err)
	}
	release, err := db.AcquireActivityPostProcessLock(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := db.BeginRuleGearImport(ctx, owner, id, ""); err != nil {
		t.Fatal(err)
	}
	check := func(pending bool, distance float64, deliveries int) {
		t.Helper()
		if err := db.RefreshDirectGearUsage(ctx, owner, []string{gear}); err != nil {
			t.Fatal(err)
		}
		var valid bool
		err := db.Pool.QueryRow(ctx, `SELECT a.import_pending_hash='unfinished' AND a.rule_gear_handoff_until IS NULL
			AND (g.id=ANY(a.rule_pending_gear_ids))=$4 AND ('processing'=ANY(a.rule_unavailable_sources))=$4
			AND g.total_distance_m=$5
			AND (SELECT count(*) FROM notifications WHERE user_id=$1 AND category='rule')=$6
			AND (SELECT count(*) FROM gear_rule_action_state WHERE user_id=$1 AND gear_id=$3)=$6
			FROM activities a JOIN gear g ON a.user_id=g.user_id WHERE a.user_id=$1 AND a.id=$2 AND g.id=$3`,
			owner, id, gear, pending, distance, deliveries).Scan(&valid)
		if err != nil || !valid {
			t.Fatalf("want pending=%v, distance=%v, deliveries=%d with retry identity retained: %v", pending, distance, deliveries, err)
		}
	}
	check(true, 0, 0)
	release() // Lose the session lock without finalizing the import.
	check(false, 1000, 0)
	insertActivityForUsageTest(t, db, owner, gear, 1000, 60, 90, 10, 20)
	check(false, 2000, 1)
}

func TestGearImportExpiredMultisportHandoffWaitsForRecordingLock(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	owner := insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Recording")
	id := insertActivityForUsageTest(t, db, owner, gear, 1000, 60, 90, 10, 20)
	release, err := db.AcquireMultisportImportLock(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET sport_type='multisport', import_pending_hash='recording',
		rule_pending_gear_ids=ARRAY[$1::uuid] WHERE id=$2`, gear, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET rule_gear_handoff_until=clock_timestamp()-interval '1 second' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	check := func(distance float64) {
		t.Helper()
		if err := db.UpdateGearStatsOwnerVerified(ctx, gear); err != nil {
			t.Fatal(err)
		}
		if g, err := db.GetGear(ctx, gear); err != nil || g.TotalDistanceM != distance {
			t.Fatalf("want distance=%v, got %+v: %v", distance, g, err)
		}
	}
	check(0)
	release()
	check(1000)
}

func TestImmediateGearRuleRollsBackAssignmentOnUsageFailure(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	owner := insertTestUser(t, db)
	oldID, newID := insertGearForUsageTest(t, db, owner, "Previous"), insertGearForUsageTest(t, db, owner, "Replacement")
	id := insertActivityForUsageTest(t, db, owner, oldID, 1000, 60, 90, 10, 20)
	if _, err := db.Pool.Exec(ctx, `UPDATE activity_gear_assignments SET source='rule' WHERE user_id=$1 AND activity_id=$2`, owner, id); err != nil {
		t.Fatal(err)
	}
	if err := db.RefreshDirectGearUsage(ctx, owner, []string{oldID}); err != nil {
		t.Fatal(err)
	}
	fn := "fail_gear_usage_" + id[:8]
	if _, err := db.Pool.Exec(ctx, `
		CREATE FUNCTION `+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'usage update rejected';
		END $$;
		CREATE TRIGGER `+fn+` BEFORE UPDATE ON gear FOR EACH ROW
		WHEN (NEW.id = '`+newID+`'::uuid) EXECUTE FUNCTION `+fn+`();`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Pool.Exec(context.Background(), `DROP TRIGGER `+fn+` ON gear; DROP FUNCTION `+fn+`();`); err != nil {
			t.Error(err)
		}
	}()
	changed, err := db.ApplyRuleChange(ctx, owner, id, "gear_id", newID)
	if changed || err == nil || !strings.Contains(err.Error(), "usage update rejected") {
		t.Fatalf("changed=%t err=%v", changed, err)
	}
	var unchanged bool
	if err := db.Pool.QueryRow(ctx, `SELECT aga.gear_id=$3 AND g.total_activities=1 AND
		cardinality(a.rule_pending_gear_ids)=0 AND NOT ('processing'=ANY(a.rule_unavailable_sources))
		FROM activities a JOIN activity_gear_assignments aga ON aga.activity_id=a.id JOIN gear g ON g.id=aga.gear_id
		WHERE a.user_id=$1 AND a.id=$2 AND aga.role_key='primary'`, owner, id, oldID).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("previous assignment or usage lost: %v", err)
	}
}

func TestGearUsageExcludesFusionSources(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()

	t.Run("excludes_fusion_source_and_keeps_multisport_leg", func(t *testing.T) {
		userID := insertTestUser(t, db)
		gearID := insertGearForUsageTest(t, db, userID, "Endurance Bike")
		compA := insertComponentForUsageTest(t, db, gearID, "Chain A")
		compB := insertComponentForUsageTest(t, db, gearID, "Chain B")
		if _, err := db.Pool.Exec(ctx,
			`UPDATE gear_components SET installed_at = NOW() - INTERVAL '3 hours' WHERE id IN ($1, $2)`,
			compA, compB,
		); err != nil {
			t.Fatalf("update component install times: %v", err)
		}
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO component_assignments (component_id, gear_id, installed_at)
			VALUES ($1, $2, NOW() - INTERVAL '3 hours')`,
			compA, gearID,
		); err != nil {
			t.Fatalf("insert component assignment: %v", err)
		}
		km := 500.0
		rotation, err := db.CreateChainRotation(ctx, userID, gearID, &ChainRotationGroupCreate{
			Name:           "Chain Rotation",
			SwapIntervalKM: &km,
			ComponentIDs:   []string{compA, compB},
		})
		if err != nil {
			t.Fatalf("CreateChainRotation: %v", err)
		}
		memberID := rotation.Members[0].ID

		// Insert activities strictly after rotation creation so chain rotation counts them.
		sourceA := insertActivityForUsageTest(t, db, userID, gearID, 30000, 3600, 3800, 400, 390)
		mergedM := insertActivityForUsageTest(t, db, userID, gearID, 32000, 3700, 3900, 420, 410)
		multisportParent := uuid.NewString()
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO activities (id, user_id, sport_type, started_at, is_group_secondary)
			VALUES ($1, $2, 'multisport', NOW() + INTERVAL '2 minutes', false)`,
			multisportParent, userID,
		); err != nil {
			t.Fatalf("insert multisport parent: %v", err)
		}
		multisportLeg := insertActivityForUsageTest(t, db, userID, gearID, 10000, 1200, 1250, 100, 95)

		if _, err := db.Pool.Exec(ctx, `
			UPDATE activities SET started_at = NOW() + INTERVAL '2 minutes' WHERE id IN ($1, $2, $3)`,
			sourceA, mergedM, multisportLeg,
		); err != nil {
			t.Fatalf("move activities after rotation start: %v", err)
		}
		// Mark sourceA as a hidden ad-hoc fusion source (is_group_secondary stays false).
		if _, err := db.Pool.Exec(ctx,
			`UPDATE activities SET parent_id = $1 WHERE id = $2`,
			mergedM, sourceA,
		); err != nil {
			t.Fatalf("hide fusion source: %v", err)
		}
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
			VALUES ($1, $2, 'gps', $3)`,
			mergedM, sourceA, userID,
		); err != nil {
			t.Fatalf("insert fusion membership: %v", err)
		}
		// Attach multisportLeg to multisportParent (parent_id IS NOT NULL, not a fusion source).
		if _, err := db.Pool.Exec(ctx,
			`UPDATE activities SET parent_id = $1 WHERE id = $2`,
			multisportParent, multisportLeg,
		); err != nil {
			t.Fatalf("attach multisport leg: %v", err)
		}

		if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, gearID); err != nil {
			t.Fatalf("RefreshGearAndDependentUsageStatsOwnerVerified: %v", err)
		}

		// Expect mergedM + multisportLeg = 2 activities, 42000 m, 4900 s moving, 5150 s elapsed, 520 m gain, 505 m loss.
		var gearActs, gearMovingS, gearTimeS int
		var gearDist, gearGain, gearLoss float64
		if err := db.Pool.QueryRow(ctx, `
			SELECT total_activities, total_distance_m, total_moving_time_s, total_time_s,
			       total_elevation_gain_m, total_elevation_loss_m
			FROM gear WHERE id = $1`, gearID,
		).Scan(&gearActs, &gearDist, &gearMovingS, &gearTimeS, &gearGain, &gearLoss); err != nil {
			t.Fatalf("query gear: %v", err)
		}
		if gearActs != 2 || gearDist != 42000 ||
			gearMovingS != 4900 || gearTimeS != 5150 ||
			gearGain != 520 || gearLoss != 505 {
			t.Fatalf("gear totals = (%d acts, %.0f m, %d/%d s, %.0f/%.0f elev), want (2, 42000, 4900/5150, 520/505)",
				gearActs, gearDist, gearMovingS, gearTimeS, gearGain, gearLoss)
		}

		var compActs int
		var compDist float64
		if err := db.Pool.QueryRow(ctx,
			`SELECT total_activities, total_distance_m FROM gear_components WHERE id = $1`, compA,
		).Scan(&compActs, &compDist); err != nil {
			t.Fatalf("query gear_components: %v", err)
		}
		if compActs != 2 || compDist != 42000 {
			t.Fatalf("gear_components totals = (%d, %.0f), want (2, 42000)", compActs, compDist)
		}

		var caActs int
		var caDist float64
		if err := db.Pool.QueryRow(ctx,
			`SELECT activities_count, distance_m FROM component_assignments WHERE component_id = $1 AND removed_at IS NULL`, compA,
		).Scan(&caActs, &caDist); err != nil {
			t.Fatalf("query component_assignments: %v", err)
		}
		if caActs != 2 || caDist != 42000 {
			t.Fatalf("component_assignments totals = (%d, %.0f), want (2, 42000)", caActs, caDist)
		}

		var memActs int
		var memDist float64
		if err := db.Pool.QueryRow(ctx,
			`SELECT total_activities, total_distance_m FROM chain_rotation_members WHERE id = $1`, memberID,
		).Scan(&memActs, &memDist); err != nil {
			t.Fatalf("query chain_rotation_members: %v", err)
		}
		if memActs != 2 || memDist != 42000 {
			t.Fatalf("chain_rotation_members totals = (%d, %.0f), want (2, 42000)", memActs, memDist)
		}

		summary, err := db.GetGearSummary(ctx, userID, GearSummaryFilter{})
		if err != nil {
			t.Fatalf("GetGearSummary: %v", err)
		}
		if summary.ActivityCount != 2 || summary.GearCount != 1 || summary.TotalDistanceM != 42000 ||
			summary.TotalMovingTimeS != 4900 || summary.TotalTimeS != 5150 ||
			summary.TotalElevationGainM != 520 || summary.TotalElevationLossM != 505 {
			t.Fatalf("GetGearSummary = %+v, want 2 activities, 1 gear, 42000 m, 4900/5150 s, 520/505 elev", summary)
		}
	})

	t.Run("all_excluded_resets_to_zero", func(t *testing.T) {
		userID := insertTestUser(t, db)
		gearID := insertGearForUsageTest(t, db, userID, "Backup Bike")
		compA := insertComponentForUsageTest(t, db, gearID, "Chain 1")
		compB := insertComponentForUsageTest(t, db, gearID, "Chain 2")
		if _, err := db.Pool.Exec(ctx,
			`UPDATE gear_components SET installed_at = NOW() - INTERVAL '3 hours' WHERE id IN ($1, $2)`,
			compA, compB,
		); err != nil {
			t.Fatalf("update component install times: %v", err)
		}
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO component_assignments (component_id, gear_id, installed_at)
			VALUES ($1, $2, NOW() - INTERVAL '3 hours')`,
			compA, gearID,
		); err != nil {
			t.Fatalf("insert component assignment: %v", err)
		}
		km := 500.0
		rotation, err := db.CreateChainRotation(ctx, userID, gearID, &ChainRotationGroupCreate{
			Name:           "Backup Rotation",
			SwapIntervalKM: &km,
			ComponentIDs:   []string{compA, compB},
		})
		if err != nil {
			t.Fatalf("CreateChainRotation: %v", err)
		}
		memberID := rotation.Members[0].ID

		sourceOnly := insertActivityForUsageTest(t, db, userID, gearID, 15000, 2000, 2100, 150, 140)
		mergedNoGear := uuid.NewString()
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO activities (id, user_id, sport_type, started_at, is_group_secondary)
			VALUES ($1, $2, 'cycling', NOW() + INTERVAL '2 minutes', false)`,
			mergedNoGear, userID,
		); err != nil {
			t.Fatalf("insert merged activity: %v", err)
		}
		if _, err := db.Pool.Exec(ctx,
			`UPDATE activities SET started_at = NOW() + INTERVAL '2 minutes' WHERE id = $1`, sourceOnly,
		); err != nil {
			t.Fatalf("move source activity: %v", err)
		}

		// Populate non-zero stats before hiding sourceOnly as a fusion source and
		// verify every table actually starts non-zero before the hide+refresh.
		if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, gearID); err != nil {
			t.Fatalf("initial refresh: %v", err)
		}
		var initGearActs, initCompActs, initCAActs, initMemActs int
		var initGearDist, initCompDist, initCADist, initMemDist float64
		if err := db.Pool.QueryRow(ctx, `SELECT total_activities, total_distance_m FROM gear WHERE id = $1`, gearID).Scan(&initGearActs, &initGearDist); err != nil {
			t.Fatal(err)
		}
		if err := db.Pool.QueryRow(ctx, `SELECT total_activities, total_distance_m FROM gear_components WHERE id = $1`, compA).Scan(&initCompActs, &initCompDist); err != nil {
			t.Fatal(err)
		}
		if err := db.Pool.QueryRow(ctx, `SELECT activities_count, distance_m FROM component_assignments WHERE component_id = $1 AND removed_at IS NULL`, compA).Scan(&initCAActs, &initCADist); err != nil {
			t.Fatal(err)
		}
		if err := db.Pool.QueryRow(ctx, `SELECT total_activities, total_distance_m FROM chain_rotation_members WHERE id = $1`, memberID).Scan(&initMemActs, &initMemDist); err != nil {
			t.Fatal(err)
		}
		initSummary, err := db.GetGearSummary(ctx, userID, GearSummaryFilter{})
		if err != nil {
			t.Fatalf("initial GetGearSummary: %v", err)
		}
		if initGearActs != 1 || initGearDist != 15000 || initCompActs != 1 || initCompDist != 15000 ||
			initCAActs != 1 || initCADist != 15000 || initMemActs != 1 || initMemDist != 15000 ||
			initSummary.ActivityCount != 1 || initSummary.TotalDistanceM != 15000 {
			t.Fatalf("initial pre-hide totals not populated: gear=(%d,%.0f) comp=(%d,%.0f) ca=(%d,%.0f) mem=(%d,%.0f) summary=%+v",
				initGearActs, initGearDist, initCompActs, initCompDist, initCAActs, initCADist, initMemActs, initMemDist, initSummary)
		}

		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
			VALUES ($1, $2, 'gps', $3)`,
			mergedNoGear, sourceOnly, userID,
		); err != nil {
			t.Fatalf("insert fusion membership: %v", err)
		}

		if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, gearID); err != nil {
			t.Fatalf("post-hide refresh: %v", err)
		}

		var gearActs, gearMovingS, gearTimeS int
		var gearDist, gearGain, gearLoss float64
		if err := db.Pool.QueryRow(ctx, `
			SELECT total_activities, total_distance_m, total_moving_time_s, total_time_s,
			       total_elevation_gain_m, total_elevation_loss_m
			FROM gear WHERE id = $1`, gearID,
		).Scan(&gearActs, &gearDist, &gearMovingS, &gearTimeS, &gearGain, &gearLoss); err != nil {
			t.Fatalf("query gear: %v", err)
		}
		if gearActs != 0 || gearDist != 0 || gearMovingS != 0 ||
			gearTimeS != 0 || gearGain != 0 || gearLoss != 0 {
			t.Fatalf("gear totals not reset to 0: (%d acts, %.0f m, %d/%d s, %.0f/%.0f elev)",
				gearActs, gearDist, gearMovingS, gearTimeS, gearGain, gearLoss)
		}

		var compActs, caActs, memActs int
		var compDist, caDist, memDist float64
		if err := db.Pool.QueryRow(ctx, `SELECT total_activities, total_distance_m FROM gear_components WHERE id = $1`, compA).Scan(&compActs, &compDist); err != nil {
			t.Fatal(err)
		}
		if err := db.Pool.QueryRow(ctx, `SELECT activities_count, distance_m FROM component_assignments WHERE component_id = $1 AND removed_at IS NULL`, compA).Scan(&caActs, &caDist); err != nil {
			t.Fatal(err)
		}
		if err := db.Pool.QueryRow(ctx, `SELECT total_activities, total_distance_m FROM chain_rotation_members WHERE id = $1`, memberID).Scan(&memActs, &memDist); err != nil {
			t.Fatal(err)
		}
		if compActs != 0 || compDist != 0 || caActs != 0 || caDist != 0 || memActs != 0 || memDist != 0 {
			t.Fatalf("dependent counters not reset to 0: comp=(%d,%.0f) ca=(%d,%.0f) mem=(%d,%.0f)",
				compActs, compDist, caActs, caDist, memActs, memDist)
		}

		summary, err := db.GetGearSummary(ctx, userID, GearSummaryFilter{})
		if err != nil {
			t.Fatalf("GetGearSummary: %v", err)
		}
		if summary.ActivityCount != 0 || summary.GearCount != 0 || summary.TotalDistanceM != 0 {
			t.Fatalf("GetGearSummary not reset to 0: %+v", summary)
		}
	})

	t.Run("excludes_legs_of_fused_or_group_secondary_multisport_parent", func(t *testing.T) {
		userID := insertTestUser(t, db)
		gearID := insertGearForUsageTest(t, db, userID, "Tri Bike")

		// 1. Fused multisport parent -> its leg must be excluded.
		fusedParent := uuid.NewString()
		mergedAct := uuid.NewString()
		for _, id := range []string{fusedParent, mergedAct} {
			if _, err := db.Pool.Exec(ctx, `
				INSERT INTO activities (id, user_id, sport_type, started_at, is_group_secondary)
				VALUES ($1, $2, 'multisport', NOW() - INTERVAL '1 hour', false)`,
				id, userID,
			); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Pool.Exec(ctx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, mergedAct, fusedParent); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
			VALUES ($1, $2, 'gps', $3)`,
			mergedAct, fusedParent, userID,
		); err != nil {
			t.Fatal(err)
		}
		fusedLeg := insertActivityForUsageTest(t, db, userID, gearID, 40000, 4000, 4200, 300, 300)
		if _, err := db.Pool.Exec(ctx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, fusedParent, fusedLeg); err != nil {
			t.Fatal(err)
		}

		// 2. Group-secondary multisport parent -> its leg must also be excluded.
		secParent := uuid.NewString()
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO activities (id, user_id, sport_type, started_at, is_group_secondary)
			VALUES ($1, $2, 'multisport', NOW() - INTERVAL '1 hour', true)`,
			secParent, userID,
		); err != nil {
			t.Fatal(err)
		}
		secLeg := insertActivityForUsageTest(t, db, userID, gearID, 35000, 3500, 3600, 250, 250)
		if _, err := db.Pool.Exec(ctx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, secParent, secLeg); err != nil {
			t.Fatal(err)
		}

		// 3. Visible multisport parent -> its leg MUST still count.
		visParent := uuid.NewString()
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO activities (id, user_id, sport_type, started_at, is_group_secondary)
			VALUES ($1, $2, 'multisport', NOW() - INTERVAL '1 hour', false)`,
			visParent, userID,
		); err != nil {
			t.Fatal(err)
		}
		visLeg := insertActivityForUsageTest(t, db, userID, gearID, 18000, 1800, 1900, 120, 110)
		if _, err := db.Pool.Exec(ctx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, visParent, visLeg); err != nil {
			t.Fatal(err)
		}

		// ListGearIDsForActivities on fusedParent must resolve gear assigned to its child leg.
		resolved, err := db.ListGearIDsForActivities(ctx, userID, []string{fusedParent})
		if err != nil {
			t.Fatalf("ListGearIDsForActivities(fusedParent): %v", err)
		}
		if len(resolved) != 1 || resolved[0] != gearID {
			t.Fatalf("ListGearIDsForActivities(fusedParent) = %v, want [%s]", resolved, gearID)
		}

		if err := db.RefreshGearUsageForIDs(ctx, userID, []string{gearID}); err != nil {
			t.Fatalf("RefreshGearUsageForIDs: %v", err)
		}

		var gotActs int
		var gotDist float64
		if err := db.Pool.QueryRow(ctx, `SELECT total_activities, total_distance_m FROM gear WHERE id = $1`, gearID).Scan(&gotActs, &gotDist); err != nil {
			t.Fatal(err)
		}
		if gotActs != 1 || gotDist != 18000 {
			t.Fatalf("gear totals = (%d, %.0f), want (1, 18000)", gotActs, gotDist)
		}

		summary, err := db.GetGearSummary(ctx, userID, GearSummaryFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if summary.ActivityCount != 1 || summary.TotalDistanceM != 18000 {
			t.Fatalf("GetGearSummary = %+v, want 1 activity, 18000 m", summary)
		}
	})

	t.Run("ignores_overrides_on_fusion_source_applies_lift_net_and_non_primary_roles", func(t *testing.T) {
		userID := insertTestUser(t, db)
		primaryGear := insertGearForUsageTest(t, db, userID, "Ski")
		sensorGear := insertGearForUsageTest(t, db, userID, "Sensor")

		// Visible activity with lift subtraction and a non-primary assignment on sensorGear.
		visibleAct := insertActivityForUsageTest(t, db, userID, primaryGear, 25000, 3000, 3600, 1500, 1600)
		if _, err := db.Pool.Exec(ctx, `
			UPDATE activities
			SET lift_distance_m = 5000, lift_ascent_m = 1000, lift_descent_m = 100, exclude_lift_subtraction = false
			WHERE id = $1`, visibleAct,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
			VALUES ($1, $2, $3, 'sensor', 'user')`,
			userID, visibleAct, sensorGear,
		); err != nil {
			t.Fatal(err)
		}

		// Hidden fusion source with huge explicit overrides on both primaryGear and sensorGear.
		hiddenSrc := insertActivityForUsageTest(t, db, userID, primaryGear, 10000, 1000, 1200, 100, 100)
		if _, err := db.Pool.Exec(ctx, `
			UPDATE activity_gear_assignments
			SET distance_m_override = 99999, moving_time_s_override = 9999
			WHERE activity_id = $1 AND gear_id = $2`, hiddenSrc, primaryGear,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source, distance_m_override)
			VALUES ($1, $2, $3, 'sensor', 'user', 88888)`,
			userID, hiddenSrc, sensorGear,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
			VALUES ($1, $2, 'gps', $3)`,
			visibleAct, hiddenSrc, userID,
		); err != nil {
			t.Fatal(err)
		}

		if err := db.RefreshGearUsageForIDs(ctx, userID, []string{primaryGear, sensorGear}); err != nil {
			t.Fatal(err)
		}

		// Expect net values from visibleAct only: distance 20000, moving 3000, gain 500, loss 1500.
		for _, tc := range []struct {
			name, id string
		}{
			{"primaryGear", primaryGear},
			{"sensorGear", sensorGear},
		} {
			var acts, movingS int
			var dist, gain, loss float64
			if err := db.Pool.QueryRow(ctx, `
				SELECT total_activities, total_distance_m, total_moving_time_s, total_elevation_gain_m, total_elevation_loss_m
				FROM gear WHERE id = $1`, tc.id,
			).Scan(&acts, &dist, &movingS, &gain, &loss); err != nil {
				t.Fatal(err)
			}
			if acts != 1 || dist != 20000 || movingS != 3000 || gain != 500 || loss != 1500 {
				t.Fatalf("%s = (%d acts, %.0f m, %d s, %.0f/%.0f elev), want (1, 20000, 3000, 500/1500)",
					tc.name, acts, dist, movingS, gain, loss)
			}
		}

		// GetGearSummary aggregates primary role only -> 1 gear (primaryGear), 20000 m.
		summary, err := db.GetGearSummary(ctx, userID, GearSummaryFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if summary.ActivityCount != 1 || summary.GearCount != 1 || summary.TotalDistanceM != 20000 {
			t.Fatalf("GetGearSummary = %+v, want 1 activity, 1 gear, 20000 m", summary)
		}
	})

	t.Run("multi_user_isolation_of_gear_refresh_helpers", func(t *testing.T) {
		owner := insertTestUser(t, db)
		other := insertTestUser(t, db)
		ownerGear := insertGearForUsageTest(t, db, owner, "Owner Bike")
		ownerAct := insertActivityForUsageTest(t, db, owner, ownerGear, 12000, 1500, 1600, 100, 100)

		// Another user must not see or refresh owner's gear.
		gotOther, err := db.ListGearIDsForActivities(ctx, other, []string{ownerAct})
		if err != nil {
			t.Fatalf("ListGearIDsForActivities(other): %v", err)
		}
		if len(gotOther) != 0 {
			t.Fatalf("other user resolved owner gear: %v", gotOther)
		}
		if _, err := db.RefreshGearUsageForActivities(ctx, other, []string{ownerAct}); err != nil {
			t.Fatalf("RefreshGearUsageForActivities(other): %v", err)
		}
		if err := db.RefreshGearUsageForIDs(ctx, other, []string{ownerGear}); err != nil {
			t.Fatalf("RefreshGearUsageForIDs(other): %v", err)
		}
		var acts int
		if err := db.Pool.QueryRow(ctx, `SELECT total_activities FROM gear WHERE id = $1`, ownerGear).Scan(&acts); err != nil {
			t.Fatal(err)
		}
		if acts != 0 {
			t.Fatalf("other user refreshed ownerGear: total_activities = %d, want 0", acts)
		}

		// Owner refreshes their own gear cleanly.
		refreshed, err := db.RefreshGearUsageForActivities(ctx, owner, []string{ownerAct})
		if err != nil {
			t.Fatalf("RefreshGearUsageForActivities(owner): %v", err)
		}
		if len(refreshed) != 1 || refreshed[0] != ownerGear {
			t.Fatalf("refreshed = %v, want [%s]", refreshed, ownerGear)
		}
		if err := db.Pool.QueryRow(ctx, `SELECT total_activities FROM gear WHERE id = $1`, ownerGear).Scan(&acts); err != nil {
			t.Fatal(err)
		}
		if acts != 1 {
			t.Fatalf("ownerGear total_activities = %d, want 1", acts)
		}
	})

	t.Run("delete_activity_and_bulk_delete_refresh_gear_including_cascaded_fusion_sources", func(t *testing.T) {
		userID := insertTestUser(t, db)
		// Drain detached recording-group refresh goroutines scheduled by
		// DeleteActivity/DeleteActivities before test teardown closes the pool.
		t.Cleanup(shutdown.Reset)
		gearSource := insertGearForUsageTest(t, db, userID, "Source Bike")
		gearMerged := insertGearForUsageTest(t, db, userID, "Merged Bike")
		gearBulk := insertGearForUsageTest(t, db, userID, "Bulk Bike")

		sourceAct := insertActivityForUsageTest(t, db, userID, gearSource, 22000, 2500, 2600, 200, 190)
		mergedAct := insertActivityForUsageTest(t, db, userID, gearMerged, 23000, 2600, 2700, 210, 200)
		if _, err := db.Pool.Exec(ctx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, mergedAct, sourceAct); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
			VALUES ($1, $2, 'gps', $3)`,
			mergedAct, sourceAct, userID,
		); err != nil {
			t.Fatal(err)
		}
		bulkAct := insertActivityForUsageTest(t, db, userID, gearBulk, 11000, 1200, 1300, 80, 70)

		if err := db.RefreshGearUsageForIDs(ctx, userID, []string{gearSource, gearMerged, gearBulk}); err != nil {
			t.Fatal(err)
		}
		assertGear := func(label, gid string, wantActs int, wantDist float64) {
			t.Helper()
			var acts int
			var dist float64
			if err := db.Pool.QueryRow(ctx, `SELECT total_activities, total_distance_m FROM gear WHERE id = $1`, gid).Scan(&acts, &dist); err != nil {
				t.Fatal(err)
			}
			if acts != wantActs || dist != wantDist {
				t.Fatalf("%s = (%d, %.0f), want (%d, %.0f)", label, acts, dist, wantActs, wantDist)
			}
		}
		assertGear("before delete gearSource", gearSource, 0, 0)
		assertGear("before delete gearMerged", gearMerged, 1, 23000)
		assertGear("before delete gearBulk", gearBulk, 1, 11000)

		// Delete mergedAct directly (retaining sourceAct): cascade drops fusion membership.
		if err := db.DeleteActivity(ctx, userID, mergedAct); err != nil {
			t.Fatalf("DeleteActivity(mergedAct): %v", err)
		}
		assertGear("after DeleteActivity gearSource", gearSource, 1, 22000)
		assertGear("after DeleteActivity gearMerged", gearMerged, 0, 0)

		// Bulk delete bulkAct and sourceAct.
		deleted, err := db.DeleteActivities(ctx, userID, []string{bulkAct, sourceAct})
		if err != nil {
			t.Fatalf("DeleteActivities: %v", err)
		}
		if deleted != 2 {
			t.Fatalf("deleted = %d, want 2", deleted)
		}
		assertGear("after DeleteActivities gearSource", gearSource, 0, 0)
		assertGear("after DeleteActivities gearBulk", gearBulk, 0, 0)
	})
}
