package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func (db *DB) UpdateSegment(ctx context.Context, segmentID, userID string, isAdmin bool, update *model.SegmentUpdate) (*model.Segment, error) {
	if segmentUpdateTouchesVersionedFields(update) && !update.NewVersion {
		return nil, fmt.Errorf("%w: segment matching, eligibility, privacy, and leaderboard metadata must use the versioned segment workflow", ErrSegmentValidation)
	}

	changes := segmentMetadataChanges(update)
	if len(changes.set) == 0 && !update.NewVersion {
		return db.GetSegment(ctx, segmentID, userID, isAdmin, false)
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin segment update tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if update.Visibility != nil || update.AccessScopeID != nil {
		ok, err := validateSegmentAccessUpdateTx(ctx, tx, segmentID, userID, isAdmin, update)
		if err != nil || !ok {
			return nil, err
		}
	}
	if len(update.AllowedPredicates) > 0 || update.SegmentType != nil {
		ok, err := changes.applyPredicatesTx(ctx, tx, segmentID, userID, isAdmin, update)
		if err != nil || !ok {
			return nil, err
		}
	}
	if len(changes.set) > 0 {
		ok, err := changes.updateTx(ctx, tx, segmentID, userID, isAdmin)
		if err != nil || !ok {
			return nil, err
		}
	}

	if update.NewVersion {
		if err := db.createNewSegmentVersionTx(ctx, tx, segmentID); err != nil {
			return nil, err
		}
	} else {
		if err := syncActiveSegmentVersionEligibilitySnapshotTx(ctx, tx, segmentID); err != nil {
			return nil, err
		}
	}
	if err := db.RebuildSegmentCourseEligibilityProjectionTx(ctx, tx, segmentID); err != nil {
		return nil, err
	}
	if err := syncPublishedCourseProjectionAccessTx(ctx, tx, segmentID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit segment update tx: %w", err)
	}

	return db.GetSegment(ctx, segmentID, userID, isAdmin, false)
}

func validateSegmentAccessUpdateTx(ctx context.Context, tx pgx.Tx, segmentID, userID string, isAdmin bool, update *model.SegmentUpdate) (bool, error) {
	var ownerUserID, currentVisibility string
	var currentAccessScopeID *string
	var err error
	if isAdmin {
		err = tx.QueryRow(ctx, `SELECT created_by, visibility, access_scope_id FROM segments WHERE id = $1 FOR UPDATE`, segmentID).
			Scan(&ownerUserID, &currentVisibility, &currentAccessScopeID)
	} else {
		err = tx.QueryRow(ctx, `SELECT created_by, visibility, access_scope_id FROM segments WHERE id = $1 AND created_by = $2 FOR UPDATE`, segmentID, userID).
			Scan(&ownerUserID, &currentVisibility, &currentAccessScopeID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get segment access state for update: %w", err)
	}
	effectiveVisibility := currentVisibility
	if update.Visibility != nil {
		effectiveVisibility = strings.TrimSpace(*update.Visibility)
	}
	effectiveAccessScopeID := currentAccessScopeID
	if update.AccessScopeID != nil {
		effectiveAccessScopeID = update.AccessScopeID
	}
	if effectiveVisibility != "shared" && update.AccessScopeID == nil {
		// Leaving shared visibility clears the stored scope. Validate any
		// explicitly supplied value, including an empty string.
		effectiveAccessScopeID = nil
	}
	if err := validateSegmentAccessScopeForOwner(ctx, tx, effectiveVisibility, effectiveAccessScopeID, ownerUserID); err != nil {
		return false, err
	}
	return true, nil
}

type segmentChanges struct {
	set  []string
	args segmentQueryArgs
}

func (c *segmentChanges) assign(column string, value any) {
	c.set = append(c.set, column+" = "+c.args.bind(value))
}

func segmentMetadataChanges(update *model.SegmentUpdate) segmentChanges {
	var changes segmentChanges
	if update.Name != nil {
		changes.assign("name", *update.Name)
	}
	if update.Description != nil {
		changes.assign("description", *update.Description)
	}
	if update.SegmentType != nil {
		changes.assign("segment_type", *update.SegmentType)
	}
	if update.SegmentTypeMeta != nil {
		changes.assign("segment_type_meta", *update.SegmentTypeMeta)
	}
	if update.TerrainType != nil {
		changes.assign("terrain_type", *update.TerrainType)
	}
	if update.ClimbType != nil {
		changes.assign("climb_type", *update.ClimbType)
	}
	if update.ElevationKind != nil {
		changes.assign("elevation_kind", *update.ElevationKind)
	}
	if update.Bidirectional != nil {
		changes.assign("bidirectional", *update.Bidirectional)
	}
	// The handler routes publication through PublishSegment.
	if update.Visibility != nil {
		visibility := strings.TrimSpace(*update.Visibility)
		changes.assign("visibility", visibility)
		if visibility != "shared" {
			changes.set = append(changes.set, "access_scope_id = NULL")
		}
	}
	if update.AccessScopeID != nil {
		changes.assign("access_scope_id", *update.AccessScopeID)
	}
	return changes
}

// applyPredicatesTx distinguishes omission on a type change from an explicit
// JSON null. A false result means the segment was unavailable for update.
func (c *segmentChanges) applyPredicatesTx(ctx context.Context, tx pgx.Tx, segmentID, userID string, isAdmin bool, update *model.SegmentUpdate) (bool, error) {
	var segmentType string
	if update.SegmentType != nil {
		segmentType = *update.SegmentType
	} else {
		current, ok, err := segmentTypeForUpdateTx(ctx, tx, segmentID, userID, isAdmin)
		if err != nil || !ok {
			return false, err
		}
		segmentType = current
	}
	var predicates []sport.Predicate
	if len(update.AllowedPredicates) == 0 {
		existing, ok, err := segmentPredicatesForUpdateTx(ctx, tx, segmentID, userID, isAdmin)
		if err != nil || !ok {
			return false, err
		}
		if existing != nil || !segmentTypeUsesDerivedDefaultPredicates(segmentType) {
			return true, validateSegmentTypeChangePredicates(segmentType, existing)
		}
		predicates, err = defaultSegmentPredicatesForType(segmentType)
		if err != nil {
			return false, err
		}
	} else {
		requested, shouldSet, err := segmentPredicatesForUpdate(segmentType, update.AllowedPredicates)
		if err != nil || !shouldSet {
			return true, err
		}
		predicates = requested
	}
	raw, err := marshalSegmentPredicates(predicates)
	if err != nil {
		return false, fmt.Errorf("marshal segment predicates: %w", err)
	}
	if predicates != nil {
		c.assign("sport_group", segmentSportGroupFromPredicates(predicates))
	}
	c.assign("allowed_predicates", raw)
	return true, nil
}

func (c segmentChanges) updateTx(ctx context.Context, tx pgx.Tx, segmentID, userID string, isAdmin bool) (bool, error) {
	query := "UPDATE segments SET " + strings.Join(c.set, ", ") + " WHERE id = " + c.args.bind(segmentID)
	if !isAdmin {
		query += " AND created_by = " + c.args.bind(userID)
	}
	tag, err := tx.Exec(ctx, query, c.args...)
	if err != nil {
		return false, fmt.Errorf("update segment: %w", err)
	}
	return tag.RowsAffected() != 0, nil
}

func segmentUpdateTouchesVersionedFields(update *model.SegmentUpdate) bool {
	if update == nil {
		return false
	}
	return update.SegmentType != nil ||
		update.SegmentTypeMeta != nil ||
		update.Visibility != nil ||
		update.AccessScopeID != nil ||
		len(update.AllowedPredicates) > 0 ||
		update.Bidirectional != nil
}

func segmentTypeForUpdateTx(ctx context.Context, tx pgx.Tx, segmentID, userID string, isAdmin bool) (string, bool, error) {
	var segmentType string
	var err error
	if isAdmin {
		err = tx.QueryRow(ctx, `SELECT segment_type FROM segments WHERE id = $1 FOR UPDATE`, segmentID).Scan(&segmentType)
	} else {
		err = tx.QueryRow(ctx, `SELECT segment_type FROM segments WHERE id = $1 AND created_by = $2 FOR UPDATE`, segmentID, userID).Scan(&segmentType)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("get segment type for update: %w", err)
	}
	return segmentType, true, nil
}

func segmentPredicatesForUpdateTx(ctx context.Context, tx pgx.Tx, segmentID, userID string, isAdmin bool) ([]sport.Predicate, bool, error) {
	var raw []byte
	var err error
	if isAdmin {
		err = tx.QueryRow(ctx, `SELECT allowed_predicates FROM segments WHERE id = $1 FOR UPDATE`, segmentID).Scan(&raw)
	} else {
		err = tx.QueryRow(ctx, `SELECT allowed_predicates FROM segments WHERE id = $1 AND created_by = $2 FOR UPDATE`, segmentID, userID).Scan(&raw)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("get segment predicates for update: %w", err)
	}
	preds, err := decodeSegmentPredicates(raw)
	if err != nil {
		return nil, false, fmt.Errorf("decode segment predicates for update: %w", err)
	}
	return preds, true, nil
}

// createNewSegmentVersion copies the latest segment_version into a new version row.
func (db *DB) createNewSegmentVersion(ctx context.Context, segmentID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin create new segment version tx: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := db.createNewSegmentVersionTx(ctx, tx, segmentID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit create new segment version tx: %w", err)
	}
	return nil
}

// createNewSegmentVersionTx copies the latest segment_version into a new version row.
func (db *DB) createNewSegmentVersionTx(ctx context.Context, tx pgx.Tx, segmentID string) error {
	var actorUserID string
	if err := tx.QueryRow(ctx, `SELECT created_by FROM segments WHERE id = $1`, segmentID).Scan(&actorUserID); err != nil {
		return fmt.Errorf("select segment owner for new version: %w", err)
	}
	_, _, err := db.createNewSegmentVersionWithPolicyTx(ctx, tx, segmentID, actorUserID, "manual_new_version", "version_specific")
	return err
}

func (db *DB) createNewSegmentVersionWithPolicyTx(ctx context.Context, tx pgx.Tx, segmentID, actorUserID, operation, equivalenceDecision string) (string, string, error) {
	operationID := stableOperationHash(segmentID, actorUserID, operation, time.Now().UTC().Format(time.RFC3339Nano))
	isCheckpoint, err := segmentIsCheckpointCourseTx(ctx, tx, segmentID)
	if err != nil {
		return "", "", err
	}
	if isCheckpoint {
		return "", "", fmt.Errorf("%w: checkpoint course controls require a checkpoint version operation", ErrSegmentValidation)
	}
	before, err := LoadSegmentVersionSnapshotTx(ctx, tx, segmentID)
	if err != nil {
		return "", "", err
	}
	var versionID string
	if err := tx.QueryRow(ctx, `
		WITH boundary AS (
			SELECT NOW() AS at
		),
		next_version AS (
			SELECT COALESCE(MAX(version_number), 0) + 1 AS number
			FROM segment_versions
			WHERE segment_id = $1
		),
		active AS (
			SELECT id, segment_id, version_number, track, start_point, end_point, created_by
			FROM segment_versions
			WHERE segment_id = $1
			  AND matching_contract_key = 'course_gps_v1'
			  AND matching_contract_version = 1
			  AND validity_basis <> 'rollback_retired'
			  AND (valid_from_at IS NULL OR valid_from_at <= (SELECT at FROM boundary))
			  AND (valid_until_at IS NULL OR (SELECT at FROM boundary) < valid_until_at)
			ORDER BY COALESCE(valid_from_at, '-infinity'::timestamptz) DESC,
			         version_number DESC
			LIMIT 1
		),
		next_future AS (
			SELECT MIN(valid_from_at) AS at
			FROM segment_versions
			WHERE segment_id = $1
			  AND matching_contract_key = 'course_gps_v1'
			  AND matching_contract_version = 1
			  AND validity_basis <> 'rollback_retired'
			  AND valid_from_at > (SELECT at FROM boundary)
		),
		closed AS (
			UPDATE segment_versions sv
			SET valid_until_at = boundary.at
			FROM active, boundary
			WHERE sv.id = active.id
			  AND (sv.valid_until_at IS NULL OR sv.valid_until_at > boundary.at)
			RETURNING sv.id
		)
		INSERT INTO segment_versions (
			segment_id, version_number, track, start_point, end_point, valid_from, created_by,
			valid_from_at, valid_until_at, validity_basis, matching_contract_key, matching_contract_version, published_at
		)
		SELECT segment_id,
		       next_version.number,
		       track,
		       start_point,
		       end_point,
		       CURRENT_DATE,
		       created_by,
		       boundary.at,
		       next_future.at,
		       'editor_asserted',
		       'course_gps_v1',
		       1,
		       boundary.at
		FROM active, next_version, next_future, boundary, closed
		RETURNING id`, segmentID).Scan(&versionID); err != nil {
		return "", "", fmt.Errorf("create new segment version: %w", err)
	}
	if err := applyEquivalenceDecisionTx(ctx, tx, segmentID, versionID, "", actorUserID, operationID, equivalenceDecision, operation, nil); err != nil {
		return "", "", err
	}
	after, err := LoadSegmentVersionSnapshotTx(ctx, tx, segmentID)
	if err != nil {
		return "", "", err
	}
	beforeHash, err := segmentVersionSnapshotHash(before)
	if err != nil {
		return "", "", err
	}
	inputHash, err := segmentVersionOperationInputHash(operation, map[string]any{
		"operation":            operation,
		"equivalence_decision": equivalenceDecision,
	})
	if err != nil {
		return "", "", err
	}
	if _, err := insertSegmentVersionRevisionTx(ctx, tx, segmentID, actorUserID, operation, operation, before, after, nil, nil, nil, nil, operationID, inputHash, nil, beforeHash); err != nil {
		return "", "", err
	}
	groupID, err := activeLeaderboardEquivalenceGroupTx(ctx, tx, segmentID, versionID)
	if err != nil {
		return "", "", err
	}
	return versionID, groupID, nil
}
