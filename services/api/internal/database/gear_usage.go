package database

import (
	"context"
	"fmt"
)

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
		      WHERE aga.gear_id = $1 AND NOT a.is_group_secondary
		   ), 0),
		   total_moving_time_s = COALESCE((
		      SELECT SUM(COALESCE(aga.moving_time_s_override, a.moving_time_s, 0))
		      FROM activity_gear_assignments aga
		      JOIN activities a ON a.id = aga.activity_id
		      WHERE aga.gear_id = $1 AND NOT a.is_group_secondary
		   ), 0),
		   total_time_s = COALESCE((
		      SELECT SUM(COALESCE(a.elapsed_time_s, 0))
		      FROM activity_gear_assignments aga
		      JOIN activities a ON a.id = aga.activity_id
		      WHERE aga.gear_id = $1 AND NOT a.is_group_secondary
		   ), 0),
		   total_elevation_gain_m = COALESCE((
		      SELECT SUM(GREATEST(0,
		        COALESCE(a.elevation_gain_m, 0) -
		        CASE WHEN a.exclude_lift_subtraction THEN 0
		             ELSE COALESCE(a.lift_ascent_m, 0) END))
		      FROM activity_gear_assignments aga
		      JOIN activities a ON a.id = aga.activity_id
		      WHERE aga.gear_id = $1 AND NOT a.is_group_secondary
		   ), 0),
		   total_elevation_loss_m = COALESCE((
		      SELECT SUM(GREATEST(0,
		        COALESCE(a.elevation_loss_m, 0) -
		        CASE WHEN a.exclude_lift_subtraction THEN 0
		             ELSE COALESCE(a.lift_descent_m, 0) END))
		      FROM activity_gear_assignments aga
		      JOIN activities a ON a.id = aga.activity_id
		      WHERE aga.gear_id = $1 AND NOT a.is_group_secondary
		   ), 0),
		   total_activities = COALESCE((
		      SELECT COUNT(*)
		      FROM activity_gear_assignments aga
		      JOIN activities a ON a.id = aga.activity_id
		      WHERE aga.gear_id = $1 AND NOT a.is_group_secondary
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
				AND NOT a.is_group_secondary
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
			  AND NOT a.is_group_secondary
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
