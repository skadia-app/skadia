package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// loadWorkshopAssignments reads each role alongside effective activity totals.
// Resolve the whole session before applying time filters.
// A nil selection includes all owned gear, an empty selection none.
func loadWorkshopAssignments(ctx context.Context, q Querier, userID string, gearIDs []string) ([]workshop.Assignment, error) {
	query := `
		SELECT aga.id, aga.role_key, aga.gear_id, aga.activity_id,
		       aga.distance_m_override, aga.moving_time_s_override, ` + workshopActivityColumns + `
		  FROM activity_gear_assignments aga
		  JOIN gear g ON g.id=aga.gear_id AND g.user_id=aga.user_id
		  JOIN activities a ON a.id=aga.activity_id AND a.user_id=aga.user_id
		  LEFT JOIN activities p ON p.id=a.parent_id AND p.user_id=a.user_id
		 WHERE aga.user_id=$1`
	args := []any{userID}
	if gearIDs != nil {
		// Keep the gear index usable for targeted refreshes even on a generic plan.
		query += ` AND aga.gear_id=ANY($2::uuid[])`
		args = append(args, gearIDs)
	}
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("load workshop assignments: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (workshop.Assignment, error) {
		var r workshop.Assignment
		cols := []any{&r.AssignmentID, &r.RoleKey, &r.GearID, &r.ActivityID, &r.DistanceMOverride, &r.MovingTimeSOverride}
		err := row.Scan(append(cols, workshopActivityValues(&r)...)...)
		return r.PossibleReadings(), err
	})
}

// Keep hidden assignments in the snapshot so an approval cannot replace an
// existing primary. Both saved rows and proposals use the secondary flag to
// exclude all hidden sources and their legs from usage and lifecycle checks.
// A visible assignment excluded from usage still participates in lifecycle checks.
var workshopActivityColumns = `COALESCE(p.id::text, ''),
		       a.started_at, coalesce(a.ended_at, '0001-01-01 00:00:00+00'::timestamptz),
		       NOT (` + visibleActivityFilter + `), NOT (` + CountedActivitySQL(CountingGear) + `), COALESCE(a.exclude_lift_subtraction, false),
		       a.distance_m, a.elevation_gain_m, a.elevation_loss_m,
		       a.lift_distance_m, a.lift_ascent_m, a.lift_descent_m,
		       a.moving_time_s, ` + gearOperatingTimeSQL

func workshopActivityValues(r *workshop.Assignment) []any {
	return []any{&r.ParentID,
		&r.StartedAt, &r.EndedAt, &r.IsGroupSecondary, &r.ExcludeFromUsage, &r.ExcludeLiftSubtraction,
		&r.DistanceM, &r.ElevationGainM, &r.ElevationLossM,
		&r.LiftDistanceM, &r.LiftAscentM, &r.LiftDescentM,
		&r.MovingTimeS, &r.ElapsedTimeS}
}
