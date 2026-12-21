package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// gearUsageActivityFilter preserves visible multisport legs and selected group
// primaries. A fusion membership hides a source only while its parent points at
// that same owner's result. Legs inherit their immediate parent's visibility.
// Every usage query aliases the activity as a.
const gearUsageActivityFilter = `NOT a.is_group_secondary
    AND NOT EXISTS (
        SELECT 1 FROM activities source
        JOIN activity_fusion_memberships fm
          ON fm.source_id = source.id AND fm.user_id = source.user_id
        JOIN activities merged ON merged.id = fm.merged_id AND merged.user_id = fm.user_id
        WHERE source.user_id = a.user_id AND source.id IN (a.id, a.parent_id)
          AND source.parent_id = fm.merged_id
    )
    AND NOT EXISTS (
        SELECT 1 FROM activities parent
        WHERE parent.id = a.parent_id AND parent.user_id = a.user_id
          AND parent.is_group_secondary
    )`

// UpdateGearStatsOwnerVerified refreshes the aggregate counters on the gear row
// for gearID (total_distance_m, total_time_s, total_moving_time_s,
// total_elevation_gain_m, total_elevation_loss_m, total_activities).
//
// The caller MUST verify ownership of gearID via VerifyGearOwnership
// (or via an upstream RLS-scoped query) before invoking this function.
// This function trusts the caller — it does not re-check user_id ownership.
func (db *DB) UpdateGearStatsOwnerVerified(ctx context.Context, gearID string) error {
	return db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, gearID)
}

func (db *DB) updateGearStatsOwnerVerifiedOn(ctx context.Context, q Querier, gearID string) error {
	_, err := q.Exec(ctx,
		`UPDATE gear SET
		   total_distance_m = COALESCE((
		      SELECT SUM(COALESCE(
		        aga.distance_m_override,
		        GREATEST(0,
		          COALESCE(a.distance_m, 0) -
		          CASE WHEN a.exclude_lift_subtraction THEN 0
		               ELSE COALESCE(a.lift_distance_m, 0) END),
		        0))
		      FROM activity_gear_assignments aga
		      JOIN activities a ON a.id = aga.activity_id
		      WHERE aga.gear_id = $1 AND `+gearUsageActivityFilter+`
		   ), 0),
		   total_moving_time_s = COALESCE((
		      SELECT SUM(COALESCE(aga.moving_time_s_override, a.moving_time_s, 0))
		      FROM activity_gear_assignments aga
		      JOIN activities a ON a.id = aga.activity_id
		      WHERE aga.gear_id = $1 AND `+gearUsageActivityFilter+`
		   ), 0),
		   total_time_s = COALESCE((
		      SELECT SUM(COALESCE(a.elapsed_time_s, 0))
		      FROM activity_gear_assignments aga
		      JOIN activities a ON a.id = aga.activity_id
		      WHERE aga.gear_id = $1 AND `+gearUsageActivityFilter+`
		   ), 0),
		   total_elevation_gain_m = COALESCE((
		      SELECT SUM(GREATEST(0,
		        COALESCE(a.elevation_gain_m, 0) -
		        CASE WHEN a.exclude_lift_subtraction THEN 0
		             ELSE COALESCE(a.lift_ascent_m, 0) END))
		      FROM activity_gear_assignments aga
		      JOIN activities a ON a.id = aga.activity_id
		      WHERE aga.gear_id = $1 AND `+gearUsageActivityFilter+`
		   ), 0),
		   total_elevation_loss_m = COALESCE((
		      SELECT SUM(GREATEST(0,
		        COALESCE(a.elevation_loss_m, 0) -
		        CASE WHEN a.exclude_lift_subtraction THEN 0
		             ELSE COALESCE(a.lift_descent_m, 0) END))
		      FROM activity_gear_assignments aga
		      JOIN activities a ON a.id = aga.activity_id
		      WHERE aga.gear_id = $1 AND `+gearUsageActivityFilter+`
		   ), 0),
		   total_activities = COALESCE((
		      SELECT COUNT(*)
		      FROM activity_gear_assignments aga
		      JOIN activities a ON a.id = aga.activity_id
		      WHERE aga.gear_id = $1 AND `+gearUsageActivityFilter+`
		   ), 0)
		 WHERE id = $1`, gearID,
	)
	if err != nil {
		return fmt.Errorf("update gear stats: %w", err)
	}
	return nil
}

// UpdateComponentUsageStatsOwnerVerified refreshes per-component usage counters
// by aggregating activity_gear_assignments that fall within the component's
// installation window. Writes both gear_components.total_* aggregates and the
// per-assignment counters on component_assignments. Boundary uses the
// assignment's installed_at/removed_at, falling back to the component's
// installed_at/removed_at if no per-assignment row exists yet.
//
// The caller MUST verify ownership of componentID (e.g. via VerifyComponentOwnership
// or via an upstream RLS-scoped query) before invoking this function.
// This function trusts the caller — it does not re-check user_id ownership.
func (db *DB) UpdateComponentUsageStatsOwnerVerified(ctx context.Context, componentID string) error {
	return db.updateComponentUsageStatsOwnerVerifiedOn(ctx, db.Pool, componentID)
}

func (db *DB) updateComponentUsageStatsOwnerVerifiedOn(ctx context.Context, q Querier, componentID string) error {
	_, err := q.Exec(ctx, `
		WITH usage AS (
			SELECT
					gc.id AS component_id,
					ca.id AS assignment_id,
					COALESCE(SUM(CASE WHEN a.id IS NULL THEN 0 ELSE COALESCE(
						aga.distance_m_override,
						GREATEST(0,
							COALESCE(a.distance_m, 0) -
							CASE WHEN a.exclude_lift_subtraction THEN 0
							     ELSE COALESCE(a.lift_distance_m, 0) END),
						0) END), 0) AS distance_m,
					COALESCE(SUM(CASE WHEN a.id IS NULL THEN 0 ELSE COALESCE(aga.moving_time_s_override, a.moving_time_s, 0) END), 0) AS moving_time_s,
					COALESCE(SUM(CASE WHEN a.id IS NULL THEN 0 ELSE COALESCE(a.elapsed_time_s, 0) END), 0) AS time_s,
					COALESCE(SUM(CASE WHEN a.id IS NULL THEN 0 ELSE GREATEST(0,
						COALESCE(a.elevation_gain_m, 0) -
						CASE WHEN a.exclude_lift_subtraction THEN 0
						     ELSE COALESCE(a.lift_ascent_m, 0) END) END), 0) AS elevation_gain_m,
					COALESCE(SUM(CASE WHEN a.id IS NULL THEN 0 ELSE GREATEST(0,
						COALESCE(a.elevation_loss_m, 0) -
						CASE WHEN a.exclude_lift_subtraction THEN 0
						     ELSE COALESCE(a.lift_descent_m, 0) END) END), 0) AS elevation_loss_m,
					COUNT(a.id) AS activities_count
				FROM gear_components gc
			LEFT JOIN component_assignments ca ON ca.component_id = gc.id AND ca.removed_at IS NULL
			LEFT JOIN activity_gear_assignments aga ON aga.gear_id = gc.gear_id
			LEFT JOIN activities a ON a.id = aga.activity_id
				AND `+gearUsageActivityFilter+`
				AND a.started_at >= COALESCE(ca.installed_at, gc.installed_at, '-infinity'::timestamptz)
				AND a.started_at < COALESCE(ca.removed_at, gc.removed_at, 'infinity'::timestamptz)
			WHERE gc.id = $1
			GROUP BY gc.id, ca.id
		),
		update_component AS (
			UPDATE gear_components gc
			SET total_distance_m = usage.distance_m,
			    total_moving_time_s = usage.moving_time_s,
			    total_time_s = usage.time_s,
			    total_elevation_gain_m = usage.elevation_gain_m,
			    total_elevation_loss_m = usage.elevation_loss_m,
			    total_activities = usage.activities_count
			FROM usage
			WHERE gc.id = usage.component_id
			RETURNING usage.*
		)
		UPDATE component_assignments ca
		SET distance_m = update_component.distance_m,
		    moving_time_s = update_component.moving_time_s,
		    time_s = update_component.time_s,
		    elevation_gain_m = update_component.elevation_gain_m,
		    elevation_loss_m = update_component.elevation_loss_m,
		    activities_count = update_component.activities_count
		FROM update_component
		WHERE ca.id = update_component.assignment_id`, componentID)
	if err != nil {
		return fmt.Errorf("update component usage stats: %w", err)
	}
	return nil
}

// UpdateChainRotationMemberStatsOwnerVerified refreshes per-member usage
// counters for a single chain-rotation member. Only activities that occurred
// AFTER the member's last swap (or after the rotation group's creation if never
// swapped) AND while the member's component was installed are counted. When the
// join produces no rows (e.g. the only assignment was deleted), the counters are
// reset to zero.
//
// The caller MUST verify ownership of memberID (via the parent gear's ownership
// or via an upstream RLS-scoped query) before invoking this function.
// This function trusts the caller — it does not re-check user_id ownership.
func (db *DB) UpdateChainRotationMemberStatsOwnerVerified(ctx context.Context, memberID string) error {
	return db.updateChainRotationMemberStatsOwnerVerifiedOn(ctx, db.Pool, memberID)
}

func (db *DB) updateChainRotationMemberStatsOwnerVerifiedOn(ctx context.Context, q Querier, memberID string) error {
	tag, err := q.Exec(ctx, `
		UPDATE chain_rotation_members cm
		SET total_distance_m = COALESCE(src.distance_m, 0),
		    total_moving_time_s = COALESCE(src.moving_time_s, 0),
		    total_time_s = COALESCE(src.time_s, 0),
		    total_elevation_gain_m = COALESCE(src.elevation_gain_m, 0),
		    total_elevation_loss_m = COALESCE(src.elevation_loss_m, 0),
		    total_activities = COALESCE(src.activities_count, 0)
		FROM (
			SELECT
					cm.id AS member_id,
					SUM(COALESCE(
						aga.distance_m_override,
						GREATEST(0,
							COALESCE(a.distance_m, 0) -
							CASE WHEN a.exclude_lift_subtraction THEN 0
							     ELSE COALESCE(a.lift_distance_m, 0) END),
						0)) AS distance_m,
					SUM(COALESCE(aga.moving_time_s_override, a.moving_time_s, 0)) AS moving_time_s,
					SUM(COALESCE(a.elapsed_time_s, 0)) AS time_s,
					SUM(GREATEST(0,
						COALESCE(a.elevation_gain_m, 0) -
						CASE WHEN a.exclude_lift_subtraction THEN 0
						     ELSE COALESCE(a.lift_ascent_m, 0) END)) AS elevation_gain_m,
					SUM(GREATEST(0,
						COALESCE(a.elevation_loss_m, 0) -
						CASE WHEN a.exclude_lift_subtraction THEN 0
						     ELSE COALESCE(a.lift_descent_m, 0) END)) AS elevation_loss_m,
					COUNT(a.id) AS activities_count
			FROM chain_rotation_members cm
			JOIN chain_rotation_groups crg ON crg.id = cm.group_id
			JOIN gear_components gc ON gc.id = cm.component_id
			JOIN activity_gear_assignments aga ON aga.gear_id = crg.gear_id
			JOIN activities a ON a.id = aga.activity_id
			WHERE cm.id = $1
			  AND `+gearUsageActivityFilter+`
			  AND a.started_at >= COALESCE(cm.last_swapped_at, crg.created_at)
			  AND a.started_at >= COALESCE(gc.installed_at, '-infinity'::timestamptz)
			  AND a.started_at < COALESCE(gc.removed_at, 'infinity'::timestamptz)
			GROUP BY cm.id
		) src
		WHERE cm.id = $1 AND cm.id = src.member_id`, memberID)
	if err != nil {
		return fmt.Errorf("update chain rotation member stats: %w", err)
	}
	if tag.RowsAffected() == 0 {
		_, err = q.Exec(ctx, `
			UPDATE chain_rotation_members
			SET total_distance_m = 0,
			    total_moving_time_s = 0,
			    total_time_s = 0,
			    total_elevation_gain_m = 0,
			    total_elevation_loss_m = 0,
			    total_activities = 0
			WHERE id = $1`, memberID)
		if err != nil {
			return fmt.Errorf("reset chain rotation member stats: %w", err)
		}
	}
	return nil
}

// ListActiveComponentIDsForGearOwnerVerified returns the IDs of all
// currently-installed, non-retired components mounted on the given gear. Used
// to fan out usage-stat refreshes across all components when a gear's activity
// assignments change.
//
// The caller MUST verify ownership of gearID via VerifyGearOwnership
// (or via an upstream RLS-scoped query) before invoking this function.
// This function trusts the caller — it does not re-check user_id ownership.
func (db *DB) ListActiveComponentIDsForGearOwnerVerified(ctx context.Context, gearID string) ([]string, error) {
	return db.listActiveComponentIDsForGearOwnerVerifiedOn(ctx, db.Pool, gearID)
}

func (db *DB) listActiveComponentIDsForGearOwnerVerifiedOn(ctx context.Context, q Querier, gearID string) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT id::text
		FROM gear_components
		WHERE gear_id = $1
		  AND removed_at IS NULL
		  AND is_retired = false`, gearID)
	if err != nil {
		return nil, fmt.Errorf("list active components: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ListImpactedChainRotationMemberIDsForGearOwnerVerified returns IDs of all
// chain-rotation members whose group is attached to the given gear and that are
// currently participating in the rotation (either marked active OR have a swap
// history). Used to fan out member-stat refreshes when a gear's activity totals
// change.
//
// The caller MUST verify ownership of gearID via VerifyGearOwnership
// (or via an upstream RLS-scoped query) before invoking this function.
// This function trusts the caller — it does not re-check user_id ownership.
func (db *DB) ListImpactedChainRotationMemberIDsForGearOwnerVerified(ctx context.Context, gearID string) ([]string, error) {
	return db.listImpactedChainRotationMemberIDsForGearOwnerVerifiedOn(ctx, db.Pool, gearID)
}

func (db *DB) listImpactedChainRotationMemberIDsForGearOwnerVerifiedOn(ctx context.Context, q Querier, gearID string) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT cm.id::text
		FROM chain_rotation_members cm
		JOIN chain_rotation_groups crg ON crg.id = cm.group_id
		WHERE crg.gear_id = $1
		  AND (cm.is_active = true OR cm.last_swapped_at IS NOT NULL)`, gearID)
	if err != nil {
		return nil, fmt.Errorf("list impacted chain members: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// RefreshGearAndDependentUsageStatsOwnerVerified maintains totals without delivery.
func (db *DB) RefreshGearAndDependentUsageStatsOwnerVerified(ctx context.Context, gearID string) error {
	var owner string
	if err := db.Pool.QueryRow(ctx, "SELECT user_id::text FROM gear WHERE id=$1", gearID).Scan(&owner); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	return db.refreshUsage(ctx, owner, "", []string{gearID}, false)
}

func (db *DB) refreshGearAndDependentUsageStatsOwnerVerifiedOn(ctx context.Context, q Querier, gearID string) error {
	// Re-read pending registrations after acquiring the gear lock.
	var locked string
	if err := q.QueryRow(ctx, "SELECT id FROM gear WHERE id=$1 FOR UPDATE", gearID).Scan(&locked); err != nil {
		return err
	}
	var pending bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT FROM activities a JOIN gear g ON a.user_id=g.user_id WHERE g.id=$1 AND cardinality(a.rule_pending_gear_ids)>0 AND g.id=ANY(a.rule_pending_gear_ids))`, gearID).Scan(&pending); err != nil {
		return err
	}
	if pending {
		return nil
	}
	if err := db.updateGearStatsOwnerVerifiedOn(ctx, q, gearID); err != nil {
		return err
	}
	componentIDs, err := db.listActiveComponentIDsForGearOwnerVerifiedOn(ctx, q, gearID)
	if err != nil {
		return err
	}
	for _, componentID := range componentIDs {
		if err := db.updateComponentUsageStatsOwnerVerifiedOn(ctx, q, componentID); err != nil {
			return err
		}
	}
	memberIDs, err := db.listImpactedChainRotationMemberIDsForGearOwnerVerifiedOn(ctx, q, gearID)
	if err != nil {
		return err
	}
	for _, memberID := range memberIDs {
		if err := db.updateChainRotationMemberStatsOwnerVerifiedOn(ctx, q, memberID); err != nil {
			return err
		}
	}
	return nil
}

// RefreshGearUsageForActivityMetricChange refreshes usage stats for every gear
// assigned to the given activity. Called by UpdateActivityParserMetrics and
// UpdateActivityMetricsWithSportAndModifiers after the activity row is updated.
// The userID is enforced on both the assignment and the activity to keep the
// multi-user invariant; rows that do not match are silently ignored.
func (db *DB) RefreshGearUsageForActivityMetricChange(ctx context.Context, activityID string, userID string) ([]string, error) {
	return db.refreshGearUsageForActivities(ctx, []string{activityID}, userID, false)
}

// RefreshGearUsageForActivityVisibilityChange refreshes all assigned gear,
// including non-primary gear and immediate multisport children. Use it when a
// fusion or group operation changes which recordings contribute to usage;
// ordinary metric changes only need the activity's own assignments.
func (db *DB) RefreshGearUsageForActivityVisibilityChange(ctx context.Context, activityIDs []string, userID string) ([]string, error) {
	return db.refreshGearUsageForActivities(ctx, activityIDs, userID, true)
}

func (db *DB) refreshGearUsageForActivities(ctx context.Context, activityIDs []string, userID string, includeChildren bool) ([]string, error) {
	impacted, err := loadGearIDsForUsageActivities(ctx, db.Pool, activityIDs, userID, includeChildren)
	if err != nil {
		return nil, err
	}
	if len(impacted) > 0 {
		if err := db.refreshUsage(ctx, userID, "", impacted, false); err != nil {
			return nil, err
		}
	}
	return impacted, nil
}

func loadGearIDsForUsageActivities(ctx context.Context, q Querier, activityIDs []string, userID string, includeChildren bool) ([]string, error) {
	if len(activityIDs) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT DISTINCT aga.gear_id::text
		FROM activity_gear_assignments aga
		JOIN activities a ON a.id = aga.activity_id AND a.user_id = aga.user_id
        JOIN gear g ON g.id = aga.gear_id AND g.user_id = aga.user_id
		WHERE (a.id = ANY($1::uuid[]) OR ($3 AND a.parent_id IN (
            SELECT id FROM activities WHERE user_id = $2 AND id = ANY($1::uuid[]))))
		  AND aga.user_id = $2
        ORDER BY 1`, activityIDs, userID, includeChildren)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// GearSummaryFilter holds filter parameters for the gear summary aggregation.
type GearSummaryFilter struct {
	Scope          *string
	TypeKey        *string
	Since          *string // YYYY-MM-DD
	Until          *string // YYYY-MM-DD (exclusive)
	IncludeRetired bool
}

// GearSummary holds aggregated gear usage totals.
type GearSummary struct {
	TotalDistanceM      float64 `json:"total_distance_m"`
	TotalMovingTimeS    int64   `json:"total_moving_time_s"`
	TotalTimeS          int64   `json:"total_time_s"`
	TotalElevationGainM float64 `json:"total_elevation_gain_m"`
	TotalElevationLossM float64 `json:"total_elevation_loss_m"`
	ActivityCount       int64   `json:"activity_count"`
	GearCount           int64   `json:"gear_count"`
}

// GetGearSummary returns aggregated usage statistics for a user's gear items.
func (db *DB) GetGearSummary(ctx context.Context, userID string, filter GearSummaryFilter) (*GearSummary, error) {
	var summary GearSummary
	err := db.Pool.QueryRow(ctx, `
		SELECT
		  COALESCE(SUM(COALESCE(
		    aga.distance_m_override,
		    GREATEST(0,
		      COALESCE(a.distance_m, 0) -
		      CASE WHEN a.exclude_lift_subtraction THEN 0 ELSE COALESCE(a.lift_distance_m, 0) END),
		    0)), 0)                                                                  AS total_distance_m,
		  COALESCE(SUM(COALESCE(aga.moving_time_s_override, a.moving_time_s, 0)), 0)  AS total_moving_time_s,
		  COALESCE(SUM(COALESCE(a.elapsed_time_s, 0)), 0)                              AS total_time_s,
		  COALESCE(SUM(GREATEST(0,
		    COALESCE(a.elevation_gain_m, 0) -
		    CASE WHEN a.exclude_lift_subtraction THEN 0 ELSE COALESCE(a.lift_ascent_m, 0) END)), 0)
		                                                                                 AS total_elevation_gain_m,
		  COALESCE(SUM(GREATEST(0,
		    COALESCE(a.elevation_loss_m, 0) -
		    CASE WHEN a.exclude_lift_subtraction THEN 0 ELSE COALESCE(a.lift_descent_m, 0) END)), 0)
		                                                                                 AS total_elevation_loss_m,
		  COUNT(DISTINCT a.id)                                                          AS activity_count,
		  COUNT(DISTINCT aga.gear_id)                                                   AS gear_count
		FROM activities a
		JOIN activity_gear_assignments aga ON aga.activity_id = a.id AND aga.role_key = 'primary' AND aga.user_id = $1
		JOIN gear g ON g.id = aga.gear_id AND g.user_id = a.user_id
		WHERE a.user_id = $1
		  AND `+gearUsageActivityFilter+`
		  AND ($2::text IS NULL OR g.scope = $2)
		  AND ($3::text IS NULL OR g.type = $3)
		  AND ($4::date IS NULL OR a.started_at >= $4)
		  AND ($5::date IS NULL OR a.started_at <  $5)
		  AND ($6::bool OR g.is_retired = false)`,
		userID,
		filter.Scope,
		filter.TypeKey,
		filter.Since,
		filter.Until,
		filter.IncludeRetired,
	).Scan(
		&summary.TotalDistanceM,
		&summary.TotalMovingTimeS,
		&summary.TotalTimeS,
		&summary.TotalElevationGainM,
		&summary.TotalElevationLossM,
		&summary.ActivityCount,
		&summary.GearCount,
	)
	if err != nil {
		return nil, fmt.Errorf("get gear summary: %w", err)
	}
	return &summary, nil
}

// GetGearCostSummary returns the cost overview for a gear item.
func (db *DB) GetGearCostSummary(ctx context.Context, gearID string) (*model.GearCostSummary, error) {
	var s model.GearCostSummary
	err := db.Pool.QueryRow(ctx,
		`SELECT gear_id, user_id, name, total_cost, currency, cost_per_km, cost_per_hour
		 FROM gear_cost_summary WHERE gear_id = $1`,
		gearID,
	).Scan(&s.GearID, &s.UserID, &s.Name, &s.TotalCost, &s.Currency, &s.CostPerKm, &s.CostPerHour)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get gear cost summary: %w", err)
	}
	return &s, nil
}
