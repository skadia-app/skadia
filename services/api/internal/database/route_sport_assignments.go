package database

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// RouteSportAssignment gives one imported route with an open sport its sport.
type RouteSportAssignment struct {
	RouteID   string
	SportType string
	SubType   *string
}

// AssignRouteSports sets the sport of the user's routes whose sport is still
// open and returns the IDs it changed. Routes that got a sport in the meantime,
// were deleted or belong to someone else are left alone. An invalid sport
// rejects the whole request.
func (db *DB) AssignRouteSports(ctx context.Context, userID string, assignments []RouteSportAssignment) ([]string, error) {
	assigned := []string{}
	if len(assignments) == 0 {
		return assigned, nil
	}
	ids := make([]*uuid.UUID, len(assignments)) // nil for text that names no route
	sportTypes := make([]string, len(assignments))
	subTypes := make([]*string, len(assignments))
	electric := make([]bool, len(assignments))
	indoor := make([]bool, len(assignments))
	virtual := make([]bool, len(assignments))
	for i, assignment := range assignments {
		sportType, subType, patch, err := normalizePlannedRouteSportTuple(assignment.SportType, assignment.SubType)
		if err != nil {
			return nil, fmt.Errorf("normalize route sport tuple: %w", err)
		}
		modifiers := sport.ApplyModifierPatch(sport.ModifierValues{}, patch)
		if id, err := uuid.Parse(assignment.RouteID); err == nil {
			ids[i] = &id
		}
		sportTypes[i], subTypes[i] = sportType, subType
		electric[i], indoor[i], virtual[i] = modifiers.IsElectric, modifiers.IsIndoor, modifiers.IsVirtual
	}

	rows, err := db.Pool.Query(ctx, `
		UPDATE planned_routes route SET
			sport_type  = choice.sport_type,
			sub_type    = choice.sub_type,
			is_electric = route.is_electric OR choice.is_electric,
			is_indoor   = route.is_indoor OR choice.is_indoor,
			is_virtual  = route.is_virtual OR choice.is_virtual,
			version     = route.version + 1
		FROM unnest($2::uuid[], $3::text[], $4::text[], $5::bool[], $6::bool[], $7::bool[])
			AS choice(route_id, sport_type, sub_type, is_electric, is_indoor, is_virtual)
		WHERE route.id = choice.route_id
		  AND route.user_id = $1
		  AND route.sport_type = $8
		RETURNING route.id::text`,
		userID, ids, sportTypes, subTypes, electric, indoor, virtual, sport.UnknownSportType,
	)
	if err != nil {
		return nil, fmt.Errorf("assign route sports: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan assigned route: %w", err)
		}
		assigned = append(assigned, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("assign route sports: %w", err)
	}
	return assigned, nil
}
