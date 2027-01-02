package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// primaryGearIDSQL selects the main gear of an activity, or NULL. activityIDExpr
// must be a trusted SQL expression, never user input.
func primaryGearIDSQL(activityIDExpr string) string {
	return `(SELECT aga.gear_id FROM activity_gear_assignments aga
		WHERE aga.activity_id = ` + activityIDExpr + ` AND aga.role_key = 'primary' LIMIT 1)`
}

func activityGearRoleLabel(roleKey string) string {
	for _, role := range gear.Schema.AssignmentRoles {
		if role.Key == roleKey {
			return role.LabelDE
		}
	}
	return roleKey
}

// ErrUnknownGearRole reports an activity gear role key that the gear schema
// does not define.
var ErrUnknownGearRole = errors.New("unknown activity gear role")

func validActivityGearRole(roleKey string) bool {
	for _, role := range gear.Schema.AssignmentRoles {
		if role.Key == roleKey {
			return true
		}
	}
	return false
}

func defaultActivityGearRole(gearType string) string {
	if gt, ok := gear.LookupGearType(gearType); ok && gt.DefaultAssignmentRoleKey != "" {
		return gt.DefaultAssignmentRoleKey
	}
	return "primary"
}

// secondaryActivityGearRole is the role of gear next to the primary gear: its
// type's usual role, or "additional" when that role is primary.
func secondaryActivityGearRole(gearType string) string {
	if role := defaultActivityGearRole(gearType); role != "primary" {
		return role
	}
	return "additional"
}

func (db *DB) ListActivityGearAssignments(ctx context.Context, userID, activityID string) ([]model.ActivityGearAssignment, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT aga.id::text, aga.gear_id::text, g.name, g.type, aga.role_key, aga.quantity
		  FROM activity_gear_assignments aga
		  JOIN activities a ON a.id = aga.activity_id AND a.user_id = aga.user_id
		  JOIN gear g ON g.id = aga.gear_id AND g.user_id = aga.user_id
		 WHERE aga.activity_id = $1
		   AND aga.user_id = $2
		   AND a.user_id = $2
		 ORDER BY
		   CASE WHEN aga.role_key = 'primary' THEN 0 ELSE 1 END,
		   aga.created_at,
		   g.name`, activityID, userID)
	if err != nil {
		return nil, fmt.Errorf("list activity gear assignments: %w", err)
	}
	defer rows.Close()

	assignments := make([]model.ActivityGearAssignment, 0)
	for rows.Next() {
		var a model.ActivityGearAssignment
		if err := rows.Scan(&a.ID, &a.GearID, &a.GearName, &a.GearType, &a.RoleKey, &a.Quantity); err != nil {
			return nil, fmt.Errorf("scan activity gear assignment: %w", err)
		}
		a.RoleLabel = activityGearRoleLabel(a.RoleKey)
		assignments = append(assignments, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate activity gear assignments: %w", err)
	}
	return assignments, nil
}

func (db *DB) AddActivityGearAssignment(ctx context.Context, userID, activityID, gearID, roleKey string) (*model.ActivityGearAssignment, error) {
	activityID = strings.TrimSpace(activityID)
	gearID = strings.TrimSpace(gearID)
	roleKey = strings.TrimSpace(roleKey)
	if activityID == "" || gearID == "" {
		return nil, fmt.Errorf("activity and gear are required")
	}

	return db.assignActivityGear(ctx, userID, activityID, gearID, roleKey)
}

// SetActivityPrimaryGear makes gearID the activity's primary gear as the
// user's choice (source=user, so rules no longer replace it) and returns the
// primary assignment ID. A different gear that held the primary role stays on
// the activity in its gear type's default role, or as "additional" when that
// default is primary (a second bike, for example). When that gear already
// has another row on the activity, it keeps that row and only its primary
// row is dropped, so it is counted once; no gear leaves the activity. An
// assignment of gearID in any other role is promoted instead of adding a row,
// and further assignments of gearID are dropped, so its usage counts the
// activity once. Usage of both gears is refreshed in the same transaction.
func (db *DB) SetActivityPrimaryGear(ctx context.Context, userID, activityID, gearID string) (string, error) {
	a, err := db.assignActivityGear(ctx, userID, activityID, gearID, "primary")
	if err != nil {
		return "", err
	}
	return a.ID, nil
}

// Decide the role under the same activity and gear locks as the write.
// Otherwise a concurrent promotion can turn an implicit add into a second row.
func (db *DB) assignActivityGear(ctx context.Context, userID, activityID, gearID, role string) (*model.ActivityGearAssignment, error) {
	var result *model.ActivityGearAssignment
	err := db.changeAndRefreshKnownUsage(ctx, userID, activityID, []string{gearID}, true, func(tx pgx.Tx) (bool, error) {
		var gearType string
		if err := tx.QueryRow(ctx, "SELECT type FROM gear WHERE id=$1 AND user_id=$2 AND "+workshop.NotConvertedSQL, gearID, userID).Scan(&gearType); err != nil {
			return false, fmt.Errorf("load gear for assignment: %w", err)
		}
		explicit := role != ""
		if !explicit {
			role = defaultActivityGearRole(gearType)
		}
		if !validActivityGearRole(role) {
			return false, fmt.Errorf("%w %q", ErrUnknownGearRole, role)
		}
		var assignmentID string
		var err error
		if role == "primary" {
			assignmentID, err = assignPrimaryGearTx(ctx, tx, userID, activityID, gearID, explicit)
		} else {
			assignmentID, err = addSecondaryGearTx(ctx, tx, userID, activityID, gearID, role, explicit)
		}
		if err != nil {
			return false, err
		}
		if err := forgetGearRemovalsTx(ctx, tx, userID, []string{activityID}, []string{gearID}); err != nil {
			return false, err
		}
		result, err = getActivityGearAssignment(ctx, tx, userID, activityID, assignmentID)
		return err == nil, err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}

// An implicit add reuses any existing assignment. Explicit requests can
// still give the same item distinct roles.
func addSecondaryGearTx(ctx context.Context, tx pgx.Tx, userID, activityID, gearID, role string, explicit bool) (id string, err error) {
	onlyRole := ""
	if explicit {
		onlyRole = role
	}
	id, err = findGearAssignmentTx(ctx, tx, userID, activityID, gearID, onlyRole)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := CheckWorkshopAssignmentsTx(ctx, tx, userID, gearID, []string{activityID}, role); err != nil {
			return "", err
		}
		id, err = insertGearAssignmentTx(ctx, tx, userID, activityID, gearID, role, "user")
	} else if err == nil && explicit {
		err = confirmGearAssignmentTx(ctx, tx, userID, activityID, id)
	}
	return id, err
}

// findGearAssignmentTx returns the assignment of the item, primary first, or
// only one with onlyRole if that is set. It fails with pgx.ErrNoRows.
func findGearAssignmentTx(ctx context.Context, tx pgx.Tx, userID, activityID, gearID, onlyRole string) (id string, err error) {
	err = tx.QueryRow(ctx, `
		SELECT id::text FROM activity_gear_assignments
		WHERE user_id=$1 AND activity_id=$2 AND gear_id=$3 AND ($4='' OR role_key=$4)
		ORDER BY (role_key='primary') DESC, created_at, id LIMIT 1`, userID, activityID, gearID, onlyRole).Scan(&id)
	return id, err
}

func insertGearAssignmentTx(ctx context.Context, tx pgx.Tx, userID, activityID, gearID, role, source string) (id string, err error) {
	err = tx.QueryRow(ctx, `
		INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source, quantity)
		VALUES ($1, $2, $3, $4, $5, 1) RETURNING id::text`, userID, activityID, gearID, role, source).Scan(&id)
	return id, err
}

func confirmGearAssignmentTx(ctx context.Context, tx pgx.Tx, userID, activityID, id string) error {
	_, err := tx.Exec(ctx, `UPDATE activity_gear_assignments SET source='user', updated_at=now()
		WHERE user_id=$1 AND activity_id=$2 AND id=$3`, userID, activityID, id)
	return err
}

func assignPrimaryGearTx(ctx context.Context, tx pgx.Tx, userID, activityID, gearID string, explicit bool) (string, error) {
	var assignmentID string
	// changeAndRefreshUsage has locked the activity and its primary row.
	var primaryID, primaryGearID, primaryGearType string
	err := tx.QueryRow(ctx, `
			SELECT aga.id::text, aga.gear_id::text, g.type
			  FROM activity_gear_assignments aga
			  JOIN gear g ON g.id = aga.gear_id AND g.user_id = aga.user_id
			 WHERE aga.activity_id = $1
			   AND aga.user_id = $2
			   AND aga.role_key = 'primary'`, activityID, userID).Scan(&primaryID, &primaryGearID, &primaryGearType)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return "", fmt.Errorf("load primary assignment: %w", err)
	case strings.EqualFold(primaryGearID, gearID):
		if err := confirmGearAssignmentTx(ctx, tx, userID, activityID, primaryID); err != nil {
			return "", fmt.Errorf("confirm primary assignment: %w", err)
		}
		assignmentID = primaryID
	default:
		if !explicit {
			return addSecondaryGearTx(ctx, tx, userID, activityID, gearID, "additional", false)
		}
		if err := demotePrimaryGearTx(ctx, tx, userID, activityID, primaryID, primaryGearID, primaryGearType, "user"); err != nil {
			return "", err
		}
	}

	if err := CheckWorkshopAssignmentsTx(ctx, tx, userID, gearID, []string{activityID}, "primary"); err != nil {
		return "", err
	}
	if err := settleChosenGearTx(ctx, tx, userID, gearID, []string{activityID}); err != nil {
		return "", err
	}
	if assignmentID == "" {
		err = tx.QueryRow(ctx, `
				UPDATE activity_gear_assignments
				   SET role_key = 'primary', source = 'user', updated_at = now()
				 WHERE id = (
					SELECT id FROM activity_gear_assignments
					 WHERE activity_id = $1
					   AND user_id = $2
					   AND gear_id = $3
					   AND role_key <> 'primary'
					 ORDER BY created_at, id
					 LIMIT 1
				 )
				RETURNING id::text`, activityID, userID, gearID).Scan(&assignmentID)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `
					INSERT INTO activity_gear_assignments
						(id, user_id, activity_id, gear_id, role_key, source, quantity)
					VALUES (gen_random_uuid(), $2, $1, $3, 'primary', 'user', 1)
					RETURNING id::text`, activityID, userID, gearID).Scan(&assignmentID)
		}
		if err != nil {
			return "", fmt.Errorf("set primary assignment: %w", err)
		}
	}
	return assignmentID, mergeGearAssignmentsTx(ctx, tx, userID, activityID, gearID, assignmentID)
}

func demotePrimaryGearTx(ctx context.Context, tx Querier, userID, activityID, primaryID, gearID, gearType, source string) error {
	var keep string
	err := tx.QueryRow(ctx, `SELECT id::text FROM activity_gear_assignments
	WHERE user_id=$1 AND activity_id=$2 AND gear_id=$3 AND id<>$4
	ORDER BY (source=ANY($5::text[])) DESC,(source='user') DESC,created_at,id LIMIT 1`, userID, activityID, gearID, primaryID, protectedPrimaryGearSources).Scan(&keep)
	if err == nil {
		if err := mergeGearAssignmentsTx(ctx, tx, userID, activityID, gearID, keep); err != nil {
			return err
		}
		if source != "" {
			_, err = tx.Exec(ctx, `UPDATE activity_gear_assignments SET source=$2 WHERE id=$1`, keep, source)
		}
		return err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE activity_gear_assignments SET role_key=$2,source=COALESCE(NULLIF($3,''),source),updated_at=now() WHERE id=$1`, primaryID, secondaryActivityGearRole(gearType), source)
	return err
}

func (db *DB) GetActivityGearAssignment(ctx context.Context, userID, activityID, assignmentID string) (*model.ActivityGearAssignment, error) {
	return getActivityGearAssignment(ctx, db.Pool, userID, activityID, assignmentID)
}

func getActivityGearAssignment(ctx context.Context, q Querier, userID, activityID, assignmentID string) (*model.ActivityGearAssignment, error) {
	var a model.ActivityGearAssignment
	if err := q.QueryRow(ctx, `
		SELECT aga.id::text, aga.gear_id::text, g.name, g.type, aga.role_key, aga.quantity
		  FROM activity_gear_assignments aga
		  JOIN activities act ON act.id = aga.activity_id AND act.user_id = aga.user_id
		  JOIN gear g ON g.id = aga.gear_id AND g.user_id = aga.user_id
		 WHERE aga.id = $1
		   AND aga.activity_id = $2
		   AND aga.user_id = $3`, assignmentID, activityID, userID).
		Scan(&a.ID, &a.GearID, &a.GearName, &a.GearType, &a.RoleKey, &a.Quantity); err != nil {
		if err == pgx.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get activity gear assignment: %w", err)
	}
	a.RoleLabel = activityGearRoleLabel(a.RoleKey)
	return &a, nil
}

func gearIDsForRemoval(ctx context.Context, tx pgx.Tx, userID, activityID, assignmentID string) ([]string, error) {
	var removedGearID, removedRole string
	if err := tx.QueryRow(ctx, `
		SELECT gear_id::text, role_key
		  FROM activity_gear_assignments
		 WHERE id = $1
		   AND activity_id = $2
		   AND user_id = $3`, assignmentID, activityID, userID).Scan(&removedGearID, &removedRole); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("load activity gear assignment: %w", err)
	}
	gearIDs := []string{removedGearID}
	if removedRole == "primary" {
		candidate, err := solePrimaryCandidate(ctx, tx, userID, activityID, assignmentID)
		if err != nil {
			return nil, err
		}
		if candidate != nil {
			gearIDs = append(gearIDs, candidate.gearID)
		}
	}
	return gearIDs, nil
}

func (db *DB) RemoveActivityGearAssignment(ctx context.Context, userID, activityID, assignmentID string) error {
	var gearIDs []string
	resolve := func(tx pgx.Tx) ([]string, error) {
		var err error
		gearIDs, err = gearIDsForRemoval(ctx, tx, userID, activityID, assignmentID)
		return gearIDs, err
	}
	err := db.changeAndRefreshUsage(ctx, userID, activityID, nil, true, resolve, func(tx pgx.Tx) (bool, error) {
		var role, gearID string
		if err := tx.QueryRow(ctx, `
			DELETE FROM activity_gear_assignments
			 WHERE id = $1
			   AND activity_id = $2
			   AND user_id = $3
			RETURNING role_key, gear_id::text`, assignmentID, activityID, userID).Scan(&role, &gearID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return false, ErrNotFound
			}
			return false, fmt.Errorf("remove activity gear assignment: %w", err)
		}
		if err := recordGearRemovalsTx(ctx, tx, userID, []string{activityID}, []string{gearID}); err != nil {
			return false, err
		}
		if role == "primary" {
			if err := promoteSolePrimaryCandidateTx(ctx, tx, userID, activityID, gearIDs); err != nil {
				return false, err
			}
		}
		return true, nil
	}, false)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// primaryCandidate is the only remaining gear on an activity whose type
// defaults to the primary role.
type primaryCandidate struct {
	gearID       string
	additionalID string // its oldest "additional" assignment, "" if none
	retired      bool
}

// solePrimaryCandidate returns the activity's only non-primary gear whose
// schema gear type defaults to the primary role (a second bike, for
// example), ignoring the assignment excludeID. Gear types missing from the
// schema never count, as the interface offers no "set as primary" for them
// either. It returns nil when there is none or more than one such gear; gear
// is counted once however many rows it has. Retired gear (either flag)
// counts as a candidate, so it keeps the choice with the user.
func solePrimaryCandidate(ctx context.Context, q Querier, userID, activityID, excludeID string) (*primaryCandidate, error) {
	rows, err := q.Query(ctx, `
		SELECT aga.gear_id::text, g.type,
		       COALESCE(g.is_retired, false) OR g.status = 'retired',
		       COALESCE((array_agg(aga.id::text ORDER BY aga.created_at, aga.id)
		                 FILTER (WHERE aga.role_key = 'additional'))[1], '')
		  FROM activity_gear_assignments aga
		  JOIN gear g ON g.id = aga.gear_id AND g.user_id = aga.user_id
		 WHERE aga.activity_id = $1
		   AND aga.user_id = $2
		   AND aga.role_key <> 'primary'
		   AND aga.id::text <> $3
		 GROUP BY aga.gear_id, g.type, g.is_retired, g.status`, activityID, userID, excludeID)
	if err != nil {
		return nil, fmt.Errorf("load primary candidates: %w", err)
	}
	defer rows.Close()
	var found *primaryCandidate
	candidates := 0
	for rows.Next() {
		var c primaryCandidate
		var gearType string
		if err := rows.Scan(&c.gearID, &gearType, &c.retired, &c.additionalID); err != nil {
			return nil, fmt.Errorf("scan primary candidate: %w", err)
		}
		if gt, ok := gear.LookupGearType(gearType); !ok || gt.DefaultAssignmentRoleKey != "primary" {
			continue
		}
		candidates++
		found = &c
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load primary candidates: %w", err)
	}
	if candidates != 1 {
		return nil, nil
	}
	return found, nil
}

// Recheck eligibility after locking the candidate gear. Its retirement
// status may have changed while the activity lock protected the assignments.
func promoteSolePrimaryCandidateTx(ctx context.Context, tx pgx.Tx, userID, activityID string, locked []string) error {
	c, err := solePrimaryCandidate(ctx, tx, userID, activityID, "")
	if err != nil {
		return err
	}
	if c == nil || c.retired || c.additionalID == "" || !slices.Contains(locked, c.gearID) {
		return nil
	}
	return promoteGearAssignmentTx(ctx, tx, userID, activityID, c.gearID, c.additionalID, "user")
}

func promoteGearAssignmentTx(ctx context.Context, tx Querier, userID, activityID, gearID, assignmentID, source string) error {
	tag, err := tx.Exec(ctx, `UPDATE activity_gear_assignments
		SET role_key='primary',source=$5,updated_at=now()
		WHERE user_id=$1 AND activity_id=$2 AND gear_id=$3 AND id=$4`, userID, activityID, gearID, assignmentID, source)
	if err != nil {
		return fmt.Errorf("promote gear assignment: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return mergeGearAssignmentsTx(ctx, tx, userID, activityID, gearID, assignmentID)
}
