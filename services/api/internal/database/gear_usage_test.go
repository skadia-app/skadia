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
	"github.com/skadia-app/skadia/services/api/internal/workshop"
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
	if gear.TotalMovingTimeS != 3000 || gear.TotalTimeS != 3000 {
		t.Fatalf("moving/operating = %d/%d, want 3000/3000", gear.TotalMovingTimeS, gear.TotalTimeS)
	}
}

// Gear does not wear during a pause: the device timer counts, else the moving
// time, and the duration only if neither is known.
func TestGearOperatingTimeExcludesPauses(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	userID := insertTestUser(t, db)
	for _, tc := range []struct {
		name          string
		timer, moving *int
		want          int64
	}{
		{"timer", new(1500), new(1200), 1500},
		{"stopped timer", new(0), new(1200), 0},
		{"no timer", nil, new(1200), 1200},
		{"duration only", nil, nil, 40000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gearID := insertGearForUsageTest(t, db, userID, "Touring Bike")
			id := insertActivityForUsageTest(t, db, userID, gearID, 10000, 1, 40000, 0, 0)
			if _, err := db.Pool.Exec(ctx, `UPDATE activities SET timer_time_s=$2, moving_time_s=$3 WHERE id=$1`, id, tc.timer, tc.moving); err != nil {
				t.Fatal(err)
			}
			if err := db.UpdateGearStatsOwnerVerified(ctx, gearID); err != nil {
				t.Fatal(err)
			}
			gear, err := db.GetGear(ctx, gearID)
			if err != nil {
				t.Fatal(err)
			}
			if gear.TotalTimeS != tc.want {
				t.Errorf("operating time = %d, want %d", gear.TotalTimeS, tc.want)
			}
		})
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
	if err := db.UpdateChainRotation(ctx, userID, group.ID, nil, nil, nil, &metric, &value); err != nil {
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
	if err := db.UpdateChainRotation(ctx, userID, group.ID, &newName, nil, nil, nil, nil); err != nil {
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
	if err := db.UpdateChainRotation(ctx, userID, group.ID, nil, &km, nil, nil, nil); err != nil {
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
	// Without a device timer the operating time is the moving time.
	if active.TotalTimeS != 3600 {
		t.Fatalf("TotalTimeS = %d, want 3600", active.TotalTimeS)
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

// Equipment that became a part keeps no totals of its own. An assignment left
// to it does not stop the refresh of the other equipment of the activity.
func TestGearUsageRefreshSkipsConvertedGear(t *testing.T) {
	db := mapLayerTestDB(t)
	userID := insertTestUser(t, db)
	bikeID, wheelID := insertGearForUsageTest(t, db, userID, "Bike"), insertGearForUsageTest(t, db, userID, "Wheel")
	activityID := insertActivityForUsageTest(t, db, userID, bikeID, 5000, 600, 900, 100, 800)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source) VALUES ($1, $2, $3, 'additional', 'user')`, []any{userID, activityID, wheelID}},
		{`UPDATE gear SET review_status = 'converted' WHERE id = $1`, []any{wheelID}},
	} {
		if _, err := db.Pool.Exec(t.Context(), q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	impacted, err := db.RefreshGearUsageForActivityMetricChange(t.Context(), activityID, userID)
	if err != nil || len(impacted) != 1 || impacted[0] != bikeID {
		t.Fatalf("refreshed %v, %v; want %s", impacted, err, bikeID)
	}
	if err := db.RecomputeLiftStats(t.Context(), userID, activityID); err != nil {
		t.Fatalf("lift totals: %v", err)
	}
	if impacted, err = db.RefreshGearUsageForActivityVisibilityChange(t.Context(), []string{activityID}, userID); err != nil || len(impacted) != 1 || impacted[0] != bikeID {
		t.Fatalf("visibility change refreshed %v, %v; want %s", impacted, err, bikeID)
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

	history, err := db.GetComponentHistory(ctx, userID, componentID)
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
	refresh := func() string {
		activity := insertActivityForUsageTest(t, db, owner, gear, 1000, 60, 90, 10, 20)
		if err := db.RefreshDirectGearUsage(ctx, owner, []string{gear}); err != nil {
			t.Fatal(err)
		}
		return activity
	}
	assertCounts := func(want int) {
		t.Helper()
		var count, notifications int
		if err := db.Pool.QueryRow(ctx, `SELECT times_applied,(SELECT count(*) FROM notifications WHERE user_id=$2 AND category='rule') FROM automation_rules WHERE id=$1`, id, owner).Scan(&count, &notifications); err != nil || count != want || notifications != want {
			t.Fatalf("applications %d, notifications %d, want %d: %v", count, notifications, want, err)
		}
	}
	activity := refresh()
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
	// Adding another role on the same activity leaves usage unchanged.
	if _, err := db.AddActivityGearAssignment(ctx, owner, activity, gear, "carried"); err != nil {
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
		if _, err := db.BeginRuleGearImport(ctx, owner, id, RecordedGear{}); err != nil {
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
	if _, err := db.BeginRuleGearImport(ctx, owner, id, RecordedGear{Items: []string{b}}); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishRuleGearImport(ctx, owner, id, false); err != nil {
		t.Fatal(err)
	}
	check(1000, 0)
	if _, err := db.Pool.Exec(ctx, `UPDATE activity_gear_assignments SET source='import' WHERE user_id=$1 AND activity_id=$2`, owner, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BeginRuleGearImport(ctx, owner, id, RecordedGear{Items: []string{b}}); err != nil {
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
		if _, err := db.BeginRuleGearImport(ctx, owner, id, RecordedGear{}); err != nil {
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
	if _, err := db.BeginRuleGearImport(ctx, owner, id, RecordedGear{}); err != nil {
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

func TestGearUsageExcludesOnlyHiddenFusionSources(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	for _, tc := range []struct {
		name            string
		parent          bool
		member          string
		sameParent      bool
		secondaryParent bool
		hiddenParent    bool
		secondary       bool
		resultSecondary bool
		wantCount       int64
	}{
		{name: "standalone", wantCount: 1},
		{name: "multisport_child", parent: true, wantCount: 1},
		{name: "group_primary_source", member: "activity", resultSecondary: true, wantCount: 1},
		{name: "source_after_group_dissolved", member: "activity"},
		{name: "group_secondary_source", member: "activity", secondary: true},
		{name: "source_under_other_parent", parent: true, member: "activity", wantCount: 1},
		{name: "ad_hoc_hidden_source", parent: true, member: "activity", sameParent: true},
		{name: "leg_of_hidden_fused_parent", parent: true, member: "parent", hiddenParent: true},
		{name: "leg_of_group_primary_source", parent: true, member: "parent", resultSecondary: true, wantCount: 1},
		{name: "leg_of_source_after_group_dissolved", parent: true, member: "parent"},
		{name: "leg_of_secondary_parent", parent: true, secondaryParent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			userID := insertGearVisibilityUser(t, db)
			gearID := insertGearForUsageTest(t, db, userID, "Tour Bike")
			componentA := insertComponentForUsageTest(t, db, gearID, "Chain A")
			componentB := insertComponentForUsageTest(t, db, gearID, "Chain B")
			if _, err := db.Pool.Exec(ctx, `UPDATE gear_components SET installed_at = NOW() - INTERVAL '2 hours'
				WHERE id IN ($1, $2)`, componentA, componentB); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `INSERT INTO component_assignments (component_id, gear_id, installed_at)
				VALUES ($1, $2, NOW() - INTERVAL '2 hours')`, componentA, gearID); err != nil {
				t.Fatal(err)
			}
			interval := 500.0
			rotation, err := db.CreateChainRotation(ctx, userID, gearID, &ChainRotationGroupCreate{
				Name: "Chain Rotation", SwapIntervalKM: &interval, ComponentIDs: []string{componentA, componentB},
			})
			if err != nil || len(rotation.Members) == 0 {
				t.Fatalf("create rotation: %v", err)
			}
			activityID := insertActivityForUsageTest(t, db, userID, gearID, 25000, 3000, 3600, 200, 300)
			if _, err := db.Pool.Exec(ctx, `UPDATE activities SET started_at = NOW() + INTERVAL '1 minute' WHERE id = $1`, activityID); err != nil {
				t.Fatal(err)
			}
			parentID, fusedID := uuid.NewString(), uuid.NewString()
			for _, id := range []string{parentID, fusedID} {
				if _, err := db.Pool.Exec(ctx, `INSERT INTO activities (id, user_id, sport_type, started_at)
					VALUES ($1, $2, 'multisport', NOW())`, id, userID); err != nil {
					t.Fatal(err)
				}
			}
			if tc.parent {
				if _, err := db.Pool.Exec(ctx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, parentID, activityID); err != nil {
					t.Fatal(err)
				}
			}
			if tc.secondary {
				if _, err := db.Pool.Exec(ctx, `UPDATE activities SET is_group_secondary = true WHERE id = $1`, activityID); err != nil {
					t.Fatal(err)
				}
			}
			if tc.hiddenParent {
				if _, err := db.Pool.Exec(ctx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, fusedID, parentID); err != nil {
					t.Fatal(err)
				}
			}
			if tc.secondaryParent {
				if _, err := db.Pool.Exec(ctx, `UPDATE activities SET is_group_secondary = true WHERE id = $1`, parentID); err != nil {
					t.Fatal(err)
				}
			}
			if tc.member != "" {
				if tc.sameParent {
					fusedID = parentID
				}
				sourceID := activityID
				if tc.member == "parent" {
					sourceID = parentID
				}
				// Multiple selected fields still describe one hidden source.
				if _, err := db.Pool.Exec(ctx, `INSERT INTO activity_fusion_memberships (user_id, merged_id, source_id, field_key)
					VALUES ($1, $2, $3, 'hr'), ($1, $2, $3, 'power')`, userID, fusedID, sourceID); err != nil {
					t.Fatal(err)
				}
				if tc.resultSecondary {
					visibilityFixture{db: db, userID: userID}.group(t, sourceID, fusedID)
				}
			}
			if err := db.UpdateGearStatsOwnerVerified(ctx, gearID); err != nil {
				t.Fatal(err)
			}
			if err := db.UpdateChainRotationMemberStatsOwnerVerified(ctx, rotation.Members[0].ID); err != nil {
				t.Fatal(err)
			}
			for _, read := range []struct{ name, query, id string }{
				{"gear", `SELECT total_activities, total_distance_m FROM gear WHERE id = $1`, gearID},
				{"component", `SELECT total_activities, total_distance_m FROM gear_components WHERE id = $1`, componentA},
				{"assignment", `SELECT activities_count, distance_m FROM component_assignments WHERE component_id = $1 AND removed_at IS NULL`, componentA},
				{"rotation", `SELECT total_activities, total_distance_m FROM chain_rotation_members WHERE id = $1`, rotation.Members[0].ID},
			} {
				var count int64
				var distance float64
				if err := db.Pool.QueryRow(ctx, read.query, read.id).Scan(&count, &distance); err != nil {
					t.Fatalf("%s: %v", read.name, err)
				}
				if count != tc.wantCount || distance != float64(tc.wantCount)*25000 {
					t.Errorf("%s usage = (%d, %.0f), want (%d, %.0f)", read.name, count, distance, tc.wantCount, float64(tc.wantCount)*25000)
				}
			}
			summary, err := db.GetGearSummary(ctx, userID, GearSummaryFilter{})
			if err != nil {
				t.Fatal(err)
			}
			if summary.ActivityCount != tc.wantCount || summary.TotalDistanceM != float64(tc.wantCount)*25000 {
				t.Errorf("summary usage = (%d, %.0f), want (%d, %.0f)", summary.ActivityCount, summary.TotalDistanceM, tc.wantCount, float64(tc.wantCount)*25000)
			}
		})
	}
}

// Gear assigned to a multisport activity and to one of its legs counts the leg.
// Parts, rotation members and the overview follow the totals of the gear.
func TestAssignedLegReplacesWholeInAllGearTotals(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Race Bike")
	componentA := insertComponentForUsageTest(t, db, gearID, "Chain A")
	componentB := insertComponentForUsageTest(t, db, gearID, "Chain B")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE gear_components SET installed_at = NOW() - INTERVAL '3 days' WHERE id IN ($1, $2)`, componentA, componentB)
	exec(`INSERT INTO component_assignments (component_id, gear_id, installed_at) VALUES ($1, $2, NOW() - INTERVAL '3 days')
		ON CONFLICT DO NOTHING`, componentA, gearID)
	km := 500.0
	rotation, err := db.CreateChainRotation(ctx, userID, gearID, &ChainRotationGroupCreate{
		Name: "Rotation", SwapIntervalKM: &km, ComponentIDs: []string{componentA, componentB},
	})
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE chain_rotation_groups SET created_at = NOW() - INTERVAL '3 days' WHERE id = $1`, rotation.ID)
	exec(`UPDATE chain_rotation_members SET last_swapped_at = NULL WHERE group_id = $1`, rotation.ID)

	// A race of 51.5 km with 40 km on the bike, and an ordinary ride on which
	// the same bike has two roles.
	whole := insertActivityForUsageTest(t, db, userID, gearID, 51500, 9000, 9600, 400, 400)
	leg := insertActivityForUsageTest(t, db, userID, gearID, 40000, 4000, 4000, 300, 300)
	ride := insertActivityForUsageTest(t, db, userID, gearID, 25000, 3000, 3600, 200, 200)
	exec(`UPDATE activities SET num_sessions = 3 WHERE id = $1`, whole)
	exec(`UPDATE activities SET parent_id = $2 WHERE id = $1`, leg, whole)
	exec(`INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source) VALUES ($1, $2, $3, 'secondary', 'user')`,
		userID, ride, gearID)

	if err := db.UpdateGearStatsOwnerVerified(ctx, gearID); err != nil {
		t.Fatal(err)
	}
	member := rotation.Members[0]
	if err := db.UpdateChainRotationMemberStatsOwnerVerified(ctx, member.ID); err != nil {
		t.Fatal(err)
	}
	for _, read := range []struct{ name, query, id string }{
		{"gear", `SELECT total_activities, total_distance_m, total_moving_time_s, total_elevation_gain_m FROM gear WHERE id = $1`, gearID},
		{"component", `SELECT total_activities, total_distance_m, total_moving_time_s, total_elevation_gain_m FROM gear_components WHERE id = $1`, componentA},
		{"mount", `SELECT activities_count, distance_m, moving_time_s, elevation_gain_m FROM component_assignments WHERE component_id = $1 AND removed_at IS NULL`, componentA},
		{"rotation", `SELECT total_activities, total_distance_m, total_moving_time_s, total_elevation_gain_m FROM chain_rotation_members WHERE id = $1`, member.ID},
	} {
		var uses, moving int64
		var distance, gain float64
		if err := db.Pool.QueryRow(ctx, read.query, read.id).Scan(&uses, &distance, &moving, &gain); err != nil {
			t.Fatalf("%s: %v", read.name, err)
		}
		if uses != 2 || distance != 65000 || moving != 7000 || gain != 500 {
			t.Errorf("%s: %d uses, %.0f m, %d s, %.0f m of ascent; want 2, 65000, 7000, 500", read.name, uses, distance, moving, gain)
		}
	}
	summary, err := db.GetGearSummary(ctx, userID, GearSummaryFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if summary.ActivityCount != 2 || summary.GearCount != 1 || summary.TotalDistanceM != 65000 || summary.TotalMovingTimeS != 7000 {
		t.Errorf("summary = %+v, want 2 activities on 1 gear item, 65000 m, 7000 s", summary)
	}
}

// Earlier versions stored the mount dates a request stated, also infinite ones.
func TestComponentUsageWithInfiniteMountDates(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	userID := insertTestUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Old Bike")
	insertActivityForUsageTest(t, db, userID, gearID, 25000, 3000, 3600, 200, 200)
	for _, tc := range []struct {
		installed, removed any
		want               float64
	}{
		{nil, nil, 25000},
		{"-infinity", nil, 25000},
		{"0001-01-01 00:00:00+00", nil, 25000},
		{"-infinity", "infinity", 25000},
		{"infinity", nil, 0},
		{"-infinity", "-infinity", 0},
		{nil, "0001-01-01 00:00:00+00", 0},
	} {
		component := insertComponentForUsageTest(t, db, gearID, "Chain")
		if _, err := db.Pool.Exec(ctx, `DELETE FROM component_assignments WHERE component_id = $1`, component); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `UPDATE gear_components SET installed_at = $2::text::timestamptz, removed_at = $3::text::timestamptz WHERE id = $1`,
			component, tc.installed, tc.removed); err != nil {
			t.Fatal(err)
		}
		if err := db.UpdateComponentUsageStatsOwnerVerified(ctx, component); err != nil {
			t.Errorf("mounted from %v to %v: %v", tc.installed, tc.removed, err)
			continue
		}
		var distance float64
		if err := db.Pool.QueryRow(ctx, `SELECT total_distance_m FROM gear_components WHERE id = $1`, component).Scan(&distance); err != nil {
			t.Fatal(err)
		}
		if distance != tc.want {
			t.Errorf("mounted from %v to %v: %.0f m, want %.0f", tc.installed, tc.removed, distance, tc.want)
		}
	}
}

// A fusion membership can commit while delete is waiting on the result row.
// Discover the affected sources only after the lock, not from stale state.
func TestDeleteActivitiesSnapshotsFusionGearAfterResultLock(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	userID := insertGearVisibilityUser(t, db)
	gearID := insertGearForUsageTest(t, db, userID, "Tour Bike")
	sourceID := insertActivityForUsageTest(t, db, userID, gearID, 25000, 3000, 3600, 200, 300)
	resultID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO activities (id, user_id, sport_type, started_at)
		VALUES ($1, $2, 'cycling', NOW())`, resultID, userID); err != nil {
		t.Fatal(err)
	}

	fusion, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var finished chan struct{}
	defer func() {
		cancel()
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cleanupCancel()
		_ = fusion.Rollback(cleanupCtx)
		if finished != nil {
			select {
			case <-finished:
			case <-cleanupCtx.Done():
				t.Error("synthetic delete did not exit after cleanup")
			}
		}
	}()
	var fusionPID int32
	if err := fusion.QueryRow(ctx, `SELECT pg_backend_pid() FROM activities
		WHERE id = $1 AND user_id = $2 FOR UPDATE`, resultID, userID).Scan(&fusionPID); err != nil {
		t.Fatal(err)
	}

	finished = make(chan struct{})
	var deleted int64
	var deleteErr error
	go func() {
		defer close(finished)
		deleted, deleteErr = db.DeleteActivities(ctx, userID, []string{resultID})
	}()

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE datname = current_database()
			  AND $1 = ANY(pg_blocking_pids(pid)))`, fusionPID).Scan(&waiting); err != nil {
			t.Fatalf("observe the synthetic delete waiting for its result lock: %v", err)
		}
		if waiting {
			break
		}
		select {
		case <-finished:
			t.Fatalf("delete returned before acquiring the result lock: %d, %v", deleted, deleteErr)
		case <-ctx.Done():
			t.Fatal("delete did not wait for the result lock")
		case <-ticker.C:
		}
	}

	if _, err := fusion.Exec(ctx, `UPDATE activities SET parent_id = $1 WHERE id = $2 AND user_id = $3`, resultID, sourceID, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := fusion.Exec(ctx, `INSERT INTO activity_fusion_memberships (user_id, merged_id, source_id, field_key)
		VALUES ($1, $2, $3, 'hr')`, userID, resultID, sourceID); err != nil {
		t.Fatal(err)
	}
	// The just-hidden source no longer contributes to its gear until the
	// delete retains it again, at which point its original usage must return.
	if _, err := fusion.Exec(ctx, `UPDATE gear SET total_activities = 0, total_distance_m = 0 WHERE id = $1`, gearID); err != nil {
		t.Fatal(err)
	}
	if err := fusion.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("delete never finished after the result lock was released")
	}
	if deleteErr != nil || deleted != 1 {
		t.Fatalf("delete returned %d, %v; want one result deleted", deleted, deleteErr)
	}
	var count int64
	var distance float64
	if err := db.Pool.QueryRow(ctx, `SELECT total_activities, total_distance_m FROM gear WHERE id = $1`, gearID).Scan(&count, &distance); err != nil {
		t.Fatal(err)
	}
	if count != 1 || distance != 25000 {
		t.Errorf("retained source gear usage = (%d, %.0f), want (1, 25000)", count, distance)
	}
}

func insertGearVisibilityUser(t *testing.T, db *DB) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO users (id, username, email, email_verified, registration_source)
        VALUES ($1, $2, $3, true, 'test')`, id, "gear-visibility-"+id, id+"@example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id); err != nil {
			t.Error(err)
		}
	})
	return id
}

func TestGearUsageMetricRefreshDoesNotIncludeChildren(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	user := insertGearVisibilityUser(t, db)
	parentGear := insertGearForUsageTest(t, db, user, "Parent Bike")
	childGear := insertGearForUsageTest(t, db, user, "Child Bike")
	parent := insertActivityForUsageTest(t, db, user, parentGear, 25000, 3000, 3600, 200, 300)
	child := insertActivityForUsageTest(t, db, user, childGear, 25000, 3000, 3600, 200, 300)
	if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET parent_id = $1 WHERE id = $2`, parent, child); err != nil {
		t.Fatal(err)
	}
	got, err := db.RefreshGearUsageForActivityMetricChange(t.Context(), parent, user)
	if err != nil || len(got) != 1 || got[0] != parentGear {
		t.Fatalf("metric refresh affected %v, %v; want only %s", got, err, parentGear)
	}
	got, err = db.RefreshGearUsageForActivityVisibilityChange(t.Context(), []string{parent}, user)
	if err != nil || len(got) != 2 {
		t.Fatalf("visibility refresh affected %v, %v; want both parent and child gear", got, err)
	}
}

func TestGearUsageCountsRolesOncePerMetric(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	owner := insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Test gear")
	activity := insertActivityForUsageTest(t, db, owner, gear, 10000, 800, 900, 700, 500)
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_gear_assignments
			(user_id, activity_id, gear_id, role_key, distance_m_override, moving_time_s_override)
		VALUES ($1, $2, $3, 'worn', 7000, 750), ($1, $2, $3, 'carried', 7000, NULL)`,
		owner, activity, gear); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET timer_time_s=elapsed_time_s WHERE id=$1`, activity); err != nil {
		t.Fatal(err)
	}
	check := func(distance float64) {
		t.Helper()
		if err := db.UpdateGearStatsOwnerVerified(ctx, gear); err != nil {
			t.Fatal(err)
		}
		g, err := db.GetGear(ctx, gear)
		if err != nil {
			t.Fatal(err)
		}
		if g.TotalDistanceM != distance || g.TotalMovingTimeS != 750 || g.TotalTimeS != 900 ||
			g.TotalElevationGainM != 700 || g.TotalElevationLossM != 500 || g.TotalActivities != 1 {
			t.Errorf("distance/moving/elapsed/gain/loss/uses = %g/%d/%d/%g/%g/%d, want %g/750/900/700/500/1",
				g.TotalDistanceM, g.TotalMovingTimeS, g.TotalTimeS, g.TotalElevationGainM, g.TotalElevationLossM, g.TotalActivities, distance)
		}
	}
	check(7000)
	if _, err := db.Pool.Exec(ctx, `
		UPDATE activity_gear_assignments SET distance_m_override=6000
		WHERE activity_id=$1 AND role_key='carried'`, activity); err != nil {
		t.Fatal(err)
	}
	check(0)
}

func TestGearUsagePrefersAssignedLegsPerGear(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	owner := insertTestUser(t, db)
	shoes := insertGearForUsageTest(t, db, owner, "Test shoes")
	watch := insertGearForUsageTest(t, db, owner, "Test watch")
	whole := insertActivityForUsageTest(t, db, owner, shoes, 50000, 5000, 6000, 500, 300)
	first := insertActivityForUsageTest(t, db, owner, shoes, 8000, 800, 900, 100, 50)
	second := insertActivityForUsageTest(t, db, owner, shoes, 4000, 400, 450, 50, 20)
	secondary := insertActivityForUsageTest(t, db, owner, watch, 8000, 800, 900, 100, 50)
	if _, err := db.Pool.Exec(ctx, `
		UPDATE activities SET parent_id=$1, is_group_secondary=(id=$4)
		WHERE id IN ($2,$3,$4)`, whole, first, second, secondary); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET timer_time_s=elapsed_time_s WHERE user_id=$1`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key)
		VALUES ($1,$2,$3,'worn')`, owner, whole, watch); err != nil {
		t.Fatal(err)
	}
	for gear, want := range map[string]usageTotals{
		shoes: {distance: 12000, moving: 1200, elapsed: 1350, gain: 150, loss: 70, count: 1},
		watch: {distance: 50000, moving: 5000, elapsed: 6000, gain: 500, loss: 300, count: 1},
	} {
		if err := db.UpdateGearStatsOwnerVerified(ctx, gear); err != nil {
			t.Fatal(err)
		}
		g, err := db.GetGear(ctx, gear)
		if err != nil {
			t.Fatal(err)
		}
		got := usageTotals{distance: g.TotalDistanceM, moving: int(g.TotalMovingTimeS), elapsed: int(g.TotalTimeS),
			gain: g.TotalElevationGainM, loss: g.TotalElevationLossM, count: g.TotalActivities}
		if got != want {
			t.Errorf("%s counters = %+v, want %+v", g.Name, got, want)
		}
	}
}

func TestWorkshopAssignmentsPreserveAccountEvidence(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	owner, other := insertTestUser(t, db), insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Test gear")
	another := insertGearForUsageTest(t, db, owner, "Another item")
	foreign := insertGearForUsageTest(t, db, other, "Test gear")
	insertActivityForUsageTest(t, db, other, foreign, 5000, 60, 120, 10, 5)
	parent := insertActivityForUsageTest(t, db, owner, another, 1000, 60, 120, 10, 5)
	activity, assignment := uuid.NewString(), uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities (user_id,id,parent_id,sport_type,started_at,distance_m,elevation_gain_m,
			lift_distance_m,exclude_lift_subtraction)
		VALUES ($1,$2,$3,'cycling','2026-01-01 10:00:00+01',0,10,0,NULL)`, owner, activity, parent); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_gear_assignments (user_id,id,activity_id,gear_id,role_key,moving_time_s_override)
		VALUES ($1,$2,$3,$4,'carried',0)`, owner, assignment, activity, gear); err != nil {
		t.Fatal(err)
	}
	all, err := loadWorkshopAssignments(ctx, db.Pool, owner, nil)
	if err != nil || len(all) != 2 {
		t.Fatalf("all gear returned %d assignments, want 2, err=%v", len(all), err)
	}
	none, err := loadWorkshopAssignments(ctx, db.Pool, owner, []string{})
	if err != nil || len(none) != 0 {
		t.Fatalf("empty selection returned %d assignments, err=%v", len(none), err)
	}
	rows, err := loadWorkshopAssignments(ctx, db.Pool, owner, []string{gear, foreign})
	if err != nil || len(rows) != 1 {
		t.Fatalf("selected gear returned %d assignments, want 1, err=%v", len(rows), err)
	}
	r := rows[0]
	if r.AssignmentID != assignment || r.GearID != gear || r.ActivityID != activity || r.ParentID != parent ||
		r.RoleKey != "carried" || !r.StartedAt.Equal(time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)) ||
		r.MovingTimeSOverride == nil || *r.MovingTimeSOverride != 0 || r.DistanceMOverride != nil ||
		r.DistanceM == nil || *r.DistanceM != 0 || r.LiftDistanceM == nil || *r.LiftDistanceM != 0 ||
		r.ElapsedTimeS != nil || r.MovingTimeS != nil || r.ElevationLossM != nil || r.ExcludeLiftSubtraction {
		t.Errorf("unexpected assignment evidence: %+v", r)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET exclude_from_gear=true WHERE id=$1`, parent); err != nil {
		t.Fatal(err)
	}
	excluded, err := loadWorkshopAssignments(ctx, db.Pool, owner, nil)
	if err != nil || len(excluded) != 2 {
		t.Fatalf("excluded parent and leg must keep their assignments: %+v, %v", excluded, err)
	}
	for _, entry := range excluded {
		if entry.IsGroupSecondary || !entry.ExcludeFromUsage {
			t.Fatalf("gear exclusion must not hide an assignment: %+v", entry)
		}
	}
	if usage, err := workshop.ResolveUsage(excluded, nil); err != nil || len(usage) != 0 {
		t.Fatalf("excluded gear must not contribute usage: %+v, %v", usage, err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET is_group_secondary=true WHERE id=$1`, parent); err != nil {
		t.Fatal(err)
	}
	hidden, err := loadWorkshopAssignments(ctx, db.Pool, owner, nil)
	if err != nil || len(hidden) != 2 || !hidden[0].IsGroupSecondary || !hidden[1].IsGroupSecondary {
		t.Fatalf("hidden parent and leg must retain both assignments without usage: %+v, %v", hidden, err)
	}
}
