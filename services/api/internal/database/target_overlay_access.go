package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func validateOverlayVisibility(visibility string, accessScopeID *string) error {
	switch strings.TrimSpace(visibility) {
	case "", "public", "private":
		if accessScopeID != nil && strings.TrimSpace(*accessScopeID) != "" {
			return fmt.Errorf("%w: access_scope_id is only valid for shared overlays", ErrTargetOverlayValidation)
		}
	case "shared":
		if accessScopeID == nil || strings.TrimSpace(*accessScopeID) == "" {
			return fmt.Errorf("%w: shared overlays require access_scope_id", ErrTargetOverlayValidation)
		}
	default:
		return fmt.Errorf("%w: invalid overlay visibility %q", ErrTargetOverlayValidation, visibility)
	}
	return nil
}

func validateAttributionMode(mode string) error {
	switch strings.TrimSpace(mode) {
	case "", "named", "anonymous_public", "moderator_only", "hidden":
		return nil
	default:
		return fmt.Errorf("%w: invalid attribution mode %q", ErrTargetOverlayValidation, mode)
	}
}

// CanViewTargetOverlaySubject decides who sees the reports, observations and
// comments on an object. seesDeleted is set for administrators: unlike
// elsewhere they see no private objects of others here, but still what deleted
// accounts shared.
func (db *DB) CanViewTargetOverlaySubject(ctx context.Context, userID string, seesDeleted bool, subjectKind, subjectID string, visibleScopes []string) (bool, error) {
	subjectKind = strings.TrimSpace(subjectKind)
	subjectID = strings.TrimSpace(subjectID)
	if err := validateOverlaySubjectKind(subjectKind); err != nil {
		return false, err
	}
	if subjectID == "" {
		return false, fmt.Errorf("%w: subject_id is required", ErrTargetOverlayValidation)
	}
	switch subjectKind {
	case "course":
		return targetCourseVisible(ctx, db, subjectID, userID, seesDeleted, visibleScopes)
	case "route_publication":
		return targetRoutePublicationVisible(ctx, db, subjectID, userID, seesDeleted, visibleScopes)
	case "place", "region":
		return targetObjectVisibleByProjection(ctx, db, subjectKind, subjectID, userID, seesDeleted, visibleScopes)
	case "collection":
		return targetCollectionVisibleBySummary(ctx, db, subjectID, userID, seesDeleted, visibleScopes)
	default:
		return false, nil
	}
}

func (db *DB) targetOverlayVisibleScopesForUser(ctx context.Context, userID string) ([]string, error) {
	if strings.TrimSpace(userID) == "" {
		return []string{}, nil
	}
	scopes, err := db.ResolveVisibleAccessScopes(ctx, userID, false, nil, nil)
	if err != nil {
		return nil, err
	}
	if scopes == nil {
		return []string{}, nil
	}
	return scopes, nil
}

func (db *DB) CanManageTargetReports(ctx context.Context, userID, subjectKind, subjectID, permission string) (bool, error) {
	userID = strings.TrimSpace(userID)
	subjectKind = strings.TrimSpace(subjectKind)
	subjectID = strings.TrimSpace(subjectID)
	if userID == "" || subjectKind == "" || subjectID == "" {
		return false, nil
	}
	if permission == "" {
		permission = "manage_reports"
	}
	switch subjectKind {
	case "course":
		var exists bool
		if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM segments WHERE id = $1 AND created_by = $2)`, subjectID, userID).Scan(&exists); err != nil {
			return false, err
		}
		if exists {
			return true, nil
		}
		return db.userHasTargetGovernancePermission(ctx, userID, subjectKind, subjectID, permission)
	case "route_publication":
		var exists bool
		if err := db.Pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM route_course_publications
				WHERE id = $1 AND actor_user_id = $2 AND retired_at IS NULL
			)
		`, subjectID, userID).Scan(&exists); err != nil {
			return false, err
		}
		if exists {
			return true, nil
		}
		return db.userHasTargetGovernancePermission(ctx, userID, subjectKind, subjectID, permission)
	case "place", "region", "collection":
		return db.CanEditTarget(ctx, userID, subjectKind, subjectID, permission)
	default:
		return false, nil
	}
}

func (db *DB) userHasTargetGovernancePermission(ctx context.Context, userID, targetKind, targetID, permission string) (bool, error) {
	targets, err := db.ListGovernanceEffectiveTargets(ctx, model.GovernanceActor{
		ActorType:   "user",
		ActorUserID: &userID,
	}, model.GovernanceEffectiveTargetFilter{
		TargetKind: targetKind,
		TargetID:   targetID,
		Permission: permission,
		Limit:      1,
	})
	if err != nil {
		return false, err
	}
	return len(targets) > 0, nil
}

func (db *DB) validateTargetOverlayAccessScopeForSubject(ctx context.Context, actorUserID, subjectKind, subjectID, visibility string, accessScopeID *string) error {
	if strings.TrimSpace(visibility) != "shared" {
		return nil
	}
	if accessScopeID == nil || strings.TrimSpace(*accessScopeID) == "" {
		return fmt.Errorf("%w: shared overlays require access_scope_id", ErrTargetOverlayValidation)
	}
	ownerUserID, err := db.targetOverlaySubjectOwnerUserID(ctx, subjectKind, subjectID)
	if err != nil {
		return err
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, "SELECT "+accesssql.OverlayScopeSQL("$1", "$2::uuid", "NULLIF($3, '')::uuid"),
		*accessScopeID, strings.TrimSpace(actorUserID), strings.TrimSpace(ownerUserID)).Scan(&exists); err != nil {
		return fmt.Errorf("validate target overlay access scope: %w", err)
	}
	if !exists {
		return fmt.Errorf("%w: access_scope_id is not valid for this overlay subject", ErrTargetOverlayValidation)
	}
	return nil
}

func (db *DB) targetOverlaySubjectOwnerUserID(ctx context.Context, subjectKind, subjectID string) (string, error) {
	var owner *string
	switch strings.TrimSpace(subjectKind) {
	case "course":
		if err := db.Pool.QueryRow(ctx, `SELECT created_by::text FROM segments WHERE id = $1`, subjectID).Scan(&owner); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return "", ErrTargetNotFound
			}
			return "", err
		}
	case "route_publication":
		if err := db.Pool.QueryRow(ctx, `SELECT actor_user_id::text FROM route_course_publications WHERE id = $1 AND retired_at IS NULL`, subjectID).Scan(&owner); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return "", ErrTargetNotFound
			}
			return "", err
		}
	case "place":
		if err := db.Pool.QueryRow(ctx, `SELECT owner_user_id::text FROM target_places WHERE id = $1 AND archived_at IS NULL`, subjectID).Scan(&owner); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return "", ErrTargetNotFound
			}
			return "", err
		}
	case "region":
		if err := db.Pool.QueryRow(ctx, `SELECT owner_user_id::text FROM target_regions WHERE id = $1 AND archived_at IS NULL`, subjectID).Scan(&owner); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return "", ErrTargetNotFound
			}
			return "", err
		}
	case "collection":
		if err := db.Pool.QueryRow(ctx, `SELECT owner_user_id::text FROM target_collections WHERE id = $1 AND archived_at IS NULL`, subjectID).Scan(&owner); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return "", ErrTargetNotFound
			}
			return "", err
		}
	default:
		return "", fmt.Errorf("%w: invalid overlay subject kind %q", ErrTargetOverlayValidation, subjectKind)
	}
	if owner == nil {
		return "", nil
	}
	return *owner, nil
}

func (db *DB) canReadOverlayRow(ctx context.Context, userID string, seesDeleted bool, subjectKind, subjectID, visibility string, accessScopeID, ownerUserID *string, visibleScopes []string) (bool, error) {
	targetVisible, err := db.CanViewTargetOverlaySubject(ctx, userID, seesDeleted, subjectKind, subjectID, visibleScopes)
	if err != nil || !targetVisible {
		return targetVisible, err
	}
	switch visibility {
	case "public":
		return true, nil
	case "shared":
		if accessScopeID == nil {
			return false, nil
		}
		if slices.Contains(visibleScopes, *accessScopeID) {
			return true, nil
		}
		if strings.TrimSpace(userID) == "" {
			return false, nil
		}
		var exists bool
		if err := db.Pool.QueryRow(ctx, `
			SELECT `+accesssql.ViewGrantSQL("$1", "$2", "$3::boolean")+`
		`, *accessScopeID, userID, seesDeleted).Scan(&exists); err != nil {
			return false, err
		}
		return exists, nil
	case "private":
		return ownerUserID != nil && strings.TrimSpace(userID) != "" && strings.TrimSpace(*ownerUserID) == strings.TrimSpace(userID), nil
	default:
		return false, nil
	}
}

// overlayVisibilitySQL limits reports, observations and user content to the
// viewer's own and those shared with them. What a deleted account wrote is left
// to administrators.
func overlayVisibilitySQL(alias, userColumn, userID string, visibleScopes []string, admin bool, args *[]any) string {
	if admin {
		return ""
	}
	var userArg any
	if strings.TrimSpace(userID) != "" {
		userArg = strings.TrimSpace(userID)
	}
	*args = append(*args, userArg)
	userRef := fmt.Sprintf("$%d::uuid", len(*args))
	*args = append(*args, visibleScopes)
	scopeRef := fmt.Sprintf("$%d::uuid[]", len(*args))
	return " AND " + accesssql.OverlayAccessSQL(alias, userColumn, userRef, scopeRef, accesssql.NoDeletedAccountSQL(alias+"."+userColumn))
}

func liveActivityAuthorizationSQL(alias, userID string, admin bool, args *[]any) string {
	if admin {
		return ""
	}
	var userArg any
	if strings.TrimSpace(userID) != "" {
		userArg = strings.TrimSpace(userID)
	}
	*args = append(*args, userArg)
	userRef := fmt.Sprintf("$%d::uuid", len(*args))
	return fmt.Sprintf(` AND (
		%[1]s.activity_id IS NULL
		OR EXISTS (
			SELECT 1
			FROM activities a
			WHERE a.id = %[1]s.activity_id
			  AND (a.visibility = 'public' OR a.user_id = %[2]s)
		)
	)`, alias, userRef)
}

func (db *DB) userOwnsActivity(ctx context.Context, userID, activityID string) (bool, error) {
	var owns bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activities WHERE id = $1 AND user_id = $2)`, activityID, userID).Scan(&owns); err != nil {
		return false, err
	}
	return owns, nil
}

func targetOverlayVisibilityOrDefault(visibility string) string {
	visibility = strings.TrimSpace(visibility)
	if visibility == "" {
		return "private"
	}
	return visibility
}

func canReadTargetReportAfterModeration(report *model.TargetReport, userID string, admin bool) bool {
	if report == nil {
		return false
	}
	if admin {
		return true
	}
	isAuthor := report.AuthorUserID != nil && strings.TrimSpace(*report.AuthorUserID) == strings.TrimSpace(userID)
	return isAuthor || report.ModerationState == "visible"
}

func (db *DB) redactTargetReportForViewer(ctx context.Context, report *model.TargetReport, userID string, admin bool) error {
	if report == nil || admin {
		return nil
	}
	isAuthor := report.AuthorUserID != nil && strings.TrimSpace(*report.AuthorUserID) == strings.TrimSpace(userID)
	if !isAuthor && report.AttributionMode != "named" {
		report.AuthorUserID = nil
	}
	if report.SourceActivityID != nil && !isAuthor {
		visible, err := db.canViewOverlaySourceActivity(ctx, userID, *report.SourceActivityID)
		if err != nil {
			return err
		}
		if !visible {
			report.SourceActivityID = nil
		}
	}
	latestStatus := ""
	if report.LatestStatus != nil {
		latestStatus = *report.LatestStatus
	}
	if (report.ModerationState == "redacted" || latestStatus == "redacted") && !isAuthor {
		report.Description = ""
		report.MediaRefs = json.RawMessage(`[]`)
	}
	return nil
}

func (db *DB) canViewOverlaySourceActivity(ctx context.Context, userID, activityID string) (bool, error) {
	var userArg any
	if strings.TrimSpace(userID) != "" {
		userArg = strings.TrimSpace(userID)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM activities
			WHERE id = $1
			  AND (visibility = 'public' OR user_id = $2::uuid)
		)
	`, strings.TrimSpace(activityID), userArg).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}
