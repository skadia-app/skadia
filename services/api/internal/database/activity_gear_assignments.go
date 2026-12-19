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
)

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

	var gearType string
	if err := db.Pool.QueryRow(ctx, `
		SELECT g.type
		  FROM gear g
		 WHERE g.id = $1
		   AND g.user_id = $2`, gearID, userID).Scan(&gearType); err != nil {
		if err == pgx.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("load gear for assignment: %w", err)
	}
	explicitRole := roleKey != ""
	if !explicitRole {
		roleKey = defaultActivityGearRole(gearType)
	}
	if !validActivityGearRole(roleKey) {
		return nil, fmt.Errorf("%w %q", ErrUnknownGearRole, roleKey)
	}

	var assignmentID string
	impacted := []string{gearID}
	if roleKey == "primary" && !explicitRole {
		// The gear type only suggests the primary role. An activity has at
		// most one primary gear, and adding gear must never displace one the
		// activity already has: the new gear then becomes "additional".
		// Making another gear the primary one needs an explicit
		// role_key=primary; the previous primary stays on the activity.
		id, err := db.addPrimaryActivityGearIfUnset(ctx, userID, activityID, gearID)
		if err != nil {
			return nil, err
		}
		if id == "" {
			roleKey = "additional"
		}
		assignmentID = id
	}

	switch {
	case assignmentID != "":
		// Added as the activity's first primary gear, or already its primary.
	case roleKey == "primary":
		// Explicit choice: refreshes usage itself and keeps the previous
		// primary gear on the activity.
		id, err := db.SetActivityPrimaryGear(ctx, userID, activityID, gearID)
		if err != nil {
			return nil, err
		}
		return db.GetActivityGearAssignment(ctx, userID, activityID, id)
	default:
		if err := db.Pool.QueryRow(ctx, `
			WITH owned AS (
				SELECT a.user_id, a.id AS activity_id, g.id AS gear_id
				  FROM activities a
				  JOIN gear g ON g.id = $3 AND g.user_id = a.user_id
				 WHERE a.id = $1
				   AND a.user_id = $2
			), inserted AS (
				INSERT INTO activity_gear_assignments
					(id, user_id, activity_id, gear_id, role_key, source, quantity)
				SELECT gen_random_uuid(), user_id, activity_id, gear_id, $4, 'user', 1
				  FROM owned
				 WHERE NOT EXISTS (
					SELECT 1 FROM activity_gear_assignments existing
					 WHERE existing.activity_id = owned.activity_id
					   AND existing.gear_id = owned.gear_id
					   AND existing.role_key = $4
				 )
				RETURNING id::text
			)
			SELECT id FROM inserted
			UNION ALL
			SELECT existing.id::text
			  FROM activity_gear_assignments existing
			  JOIN owned ON owned.activity_id = existing.activity_id AND owned.gear_id = existing.gear_id
			 WHERE existing.role_key = $4
			LIMIT 1`, activityID, userID, gearID, roleKey).Scan(&assignmentID); err != nil {
			if err == pgx.ErrNoRows {
				return nil, ErrNotFound
			}
			return nil, fmt.Errorf("add activity gear assignment: %w", err)
		}
	}

	if err := db.RefreshDirectGearUsage(ctx, userID, impacted); err != nil {
		return nil, fmt.Errorf("refresh activity gear usage: %w", err)
	}

	return db.GetActivityGearAssignment(ctx, userID, activityID, assignmentID)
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
	var assignmentID string
	err := db.changeAndRefreshUsage(ctx, userID, activityID, []string{gearID}, true, func(tx pgx.Tx) (bool, error) {
		var owned bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM gear WHERE id = $1 AND user_id = $2)`, gearID, userID).Scan(&owned); err != nil {
			return false, fmt.Errorf("check gear owner: %w", err)
		}
		if !owned {
			return false, ErrNotFound
		}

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
			return false, fmt.Errorf("load primary assignment: %w", err)
		case strings.EqualFold(primaryGearID, gearID):
			if _, err := tx.Exec(ctx, `
				UPDATE activity_gear_assignments
				   SET source = 'user', updated_at = now()
				 WHERE id = $1`, primaryID); err != nil {
				return false, fmt.Errorf("confirm primary assignment: %w", err)
			}
			assignmentID = primaryID
		default:
			// Demote the previous primary to its type's default role. If that
			// gear already has any other row on the activity, the primary row
			// is redundant and is dropped, so the gear keeps one row and its
			// usage counts the activity once.
			demoteRole := defaultActivityGearRole(primaryGearType)
			if demoteRole == "primary" {
				demoteRole = "additional"
			}
			tag, err := tx.Exec(ctx, `
				UPDATE activity_gear_assignments aga
				   SET role_key = $2, source = 'user', updated_at = now()
				 WHERE aga.id = $1
				   AND NOT EXISTS (
					SELECT 1 FROM activity_gear_assignments other
					 WHERE other.activity_id = aga.activity_id
					   AND other.gear_id = aga.gear_id
					   AND other.id <> aga.id
				   )`, primaryID, demoteRole)
			if err != nil {
				return false, fmt.Errorf("demote primary assignment: %w", err)
			}
			if tag.RowsAffected() == 0 {
				if _, err := tx.Exec(ctx, `DELETE FROM activity_gear_assignments WHERE id = $1`, primaryID); err != nil {
					return false, fmt.Errorf("drop redundant primary assignment: %w", err)
				}
			}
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
				return false, fmt.Errorf("set primary assignment: %w", err)
			}
		}
		if err := dropOtherGearAssignmentsTx(ctx, tx, userID, activityID, gearID, assignmentID); err != nil {
			return false, err
		}
		return true, nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// changeAndRefreshUsage found no activity of this user to lock, or a
		// gear row it refreshes was deleted concurrently: both are not found.
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return assignmentID, nil
}

// dropOtherGearAssignmentsTx removes every assignment of gearID on the
// activity except keepID. Usage counts each assignment row, so a gear that is
// the primary gear must not also hold another role there.
func dropOtherGearAssignmentsTx(ctx context.Context, tx pgx.Tx, userID, activityID, gearID, keepID string) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM activity_gear_assignments
		 WHERE activity_id = $1
		   AND user_id = $2
		   AND gear_id = $3
		   AND id <> $4`, activityID, userID, gearID, keepID); err != nil {
		return fmt.Errorf("drop duplicate gear assignments: %w", err)
	}
	return nil
}

// addPrimaryActivityGearIfUnset makes gearID the activity's primary gear only
// when the activity has none yet. It returns the primary assignment ID when
// gearID is (now or already) the primary gear, and "" when another gear holds
// the primary role. The insert's conflict target is the one-primary-per-
// activity index, so a concurrent add cannot displace the other gear either.
// Re-adding the current primary gear records it as the user's choice
// (source=user), so rules no longer replace it.
func (db *DB) addPrimaryActivityGearIfUnset(ctx context.Context, userID, activityID, gearID string) (string, error) {
	// A second attempt covers a primary that was removed between the
	// conflicting insert and the follow-up read.
	for range 2 {
		var owned bool
		var insertedID *string
		if err := db.Pool.QueryRow(ctx, `
			WITH owned AS (
				SELECT a.user_id, a.id AS activity_id, g.id AS gear_id
				  FROM activities a
				  JOIN gear g ON g.id = $3 AND g.user_id = a.user_id
				 WHERE a.id = $1
				   AND a.user_id = $2
			), inserted AS (
				INSERT INTO activity_gear_assignments
					(id, user_id, activity_id, gear_id, role_key, source, quantity)
				SELECT gen_random_uuid(), user_id, activity_id, gear_id, 'primary', 'user', 1
				  FROM owned
				ON CONFLICT (activity_id) WHERE role_key = 'primary' DO NOTHING
				RETURNING id::text
			)
			SELECT EXISTS (SELECT 1 FROM owned), (SELECT id FROM inserted)`, activityID, userID, gearID).
			Scan(&owned, &insertedID); err != nil {
			return "", fmt.Errorf("add primary activity gear: %w", err)
		}
		if !owned {
			return "", ErrNotFound
		}
		if insertedID != nil {
			return *insertedID, nil
		}

		// The conflicting primary may have been committed after the insert's
		// snapshot, so read it in new statements. When it is this gear, the
		// add confirms it as the user's choice.
		var primaryID string
		err := db.Pool.QueryRow(ctx, `
			UPDATE activity_gear_assignments
			   SET source = 'user', updated_at = now()
			 WHERE activity_id = $1
			   AND user_id = $2
			   AND role_key = 'primary'
			   AND gear_id = $3
			RETURNING id::text`, activityID, userID, gearID).Scan(&primaryID)
		if err == nil {
			return primaryID, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("confirm primary activity gear: %w", err)
		}
		var otherPrimary bool
		if err := db.Pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM activity_gear_assignments
				 WHERE activity_id = $1
				   AND user_id = $2
				   AND role_key = 'primary'
			)`, activityID, userID).Scan(&otherPrimary); err != nil {
			return "", fmt.Errorf("read primary activity gear: %w", err)
		}
		if otherPrimary {
			return "", nil
		}
	}
	return "", fmt.Errorf("add primary activity gear: primary changed concurrently")
}

func (db *DB) GetActivityGearAssignment(ctx context.Context, userID, activityID, assignmentID string) (*model.ActivityGearAssignment, error) {
	var a model.ActivityGearAssignment
	if err := db.Pool.QueryRow(ctx, `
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

func (db *DB) RemoveActivityGearAssignment(ctx context.Context, userID, activityID, assignmentID string) error {
	// Usage totals do not depend on the role, so only the removed gear and,
	// when the primary goes, the gear that may be promoted can change (its
	// other rows are merged into the primary one). Lock and refresh just
	// those; changeAndRefreshUsage adds the current primary gear.
	var removedGearID, removedRole string
	if err := db.Pool.QueryRow(ctx, `
		SELECT gear_id::text, role_key
		  FROM activity_gear_assignments
		 WHERE id = $1
		   AND activity_id = $2
		   AND user_id = $3`, assignmentID, activityID, userID).Scan(&removedGearID, &removedRole); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("load activity gear assignment: %w", err)
	}
	gearIDs := []string{removedGearID}
	if removedRole == "primary" {
		candidate, err := solePrimaryCandidate(ctx, db.Pool, userID, activityID, assignmentID)
		if err != nil {
			return err
		}
		if candidate != nil {
			gearIDs = append(gearIDs, candidate.gearID)
		}
	}
	err := db.changeAndRefreshUsage(ctx, userID, activityID, gearIDs, true, func(tx pgx.Tx) (bool, error) {
		var role string
		if err := tx.QueryRow(ctx, `
			DELETE FROM activity_gear_assignments
			 WHERE id = $1
			   AND activity_id = $2
			   AND user_id = $3
			RETURNING role_key`, assignmentID, activityID, userID).Scan(&role); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return false, ErrNotFound
			}
			return false, fmt.Errorf("remove activity gear assignment: %w", err)
		}
		if role == "primary" {
			if err := promoteSolePrimaryCandidateTx(ctx, tx, userID, activityID, gearIDs); err != nil {
				return false, err
			}
		}
		return true, nil
	})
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

// promoteSolePrimaryCandidateTx runs after the primary assignment of an
// activity was removed, with the activity and the gear rows in locked held
// by changeAndRefreshUsage. When exactly one remaining gear is of a type that
// defaults to the primary role and it holds the "additional" role, that row
// becomes the primary gear as the user's choice (source=user), and the
// gear's other rows are dropped so its usage counts the activity once. With
// two or more such gears the choice is left to the user. Retired gear is not
// promoted, and neither is any gear outside locked, as its gear row is not
// locked. The caller reads the removed role and the candidate before taking
// the locks, so a concurrent change in between can leave the activity
// without a primary gear: a candidate added after that read, or a
// concurrent "set as primary" that made the removed row the primary one and
// demoted the previous primary gear, which is then not in locked. This race
// is accepted: nothing is counted twice and no other gear leaves the
// activity; the user can set the primary gear again.
func promoteSolePrimaryCandidateTx(ctx context.Context, tx pgx.Tx, userID, activityID string, locked []string) error {
	c, err := solePrimaryCandidate(ctx, tx, userID, activityID, "")
	if err != nil {
		return err
	}
	if c == nil || c.retired || c.additionalID == "" || !slices.Contains(locked, c.gearID) {
		return nil
	}
	tag, err := tx.Exec(ctx, `
		UPDATE activity_gear_assignments
		   SET role_key = 'primary', source = 'user', updated_at = now()
		 WHERE id = $1`, c.additionalID)
	if err != nil {
		return fmt.Errorf("promote primary candidate: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	return dropOtherGearAssignmentsTx(ctx, tx, userID, activityID, c.gearID, c.additionalID)
}
