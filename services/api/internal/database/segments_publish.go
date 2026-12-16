package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// PublishSegment sets a private segment to public.
// Owner may publish; admins may publish any private segment (isAdmin skips ownership check).
// Returns false if segment not found, not owned (and not admin), or already public.
func (db *DB) PublishSegment(ctx context.Context, segmentID, actorID string, isAdmin bool) (bool, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin publish segment tx: %w", err)
	}
	defer tx.Rollback(ctx)
	published, _, _, err := db.publishSegmentTx(ctx, tx, segmentID, actorID, isAdmin, false)
	if err != nil {
		return false, err
	}
	if err := syncActiveSegmentVersionEligibilitySnapshotTx(ctx, tx, segmentID); err != nil {
		return false, err
	}
	if err := db.RebuildSegmentCourseEligibilityProjectionTx(ctx, tx, segmentID); err != nil {
		return false, err
	}
	if err := syncPublishedCourseProjectionAccessTx(ctx, tx, segmentID); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit publish segment tx: %w", err)
	}
	return published, nil
}

func (db *DB) PublishSegmentAndSeedRecalculationRun(ctx context.Context, segmentID, actorID string, isAdmin bool, operationID string, sourceActivityPublishConfirmed bool, metadata map[string]any) (bool, string, int, error) {
	if strings.TrimSpace(operationID) == "" {
		return false, "", 0, fmt.Errorf("%w: operation_id is required", ErrSegmentValidation)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return false, "", 0, fmt.Errorf("begin publish segment tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	published, ownerID, name, err := db.publishSegmentTx(ctx, tx, segmentID, actorID, isAdmin, sourceActivityPublishConfirmed)
	if err != nil {
		return false, "", 0, err
	}
	if !published {
		return false, "", 0, nil
	}
	if err := syncActiveSegmentVersionEligibilitySnapshotTx(ctx, tx, segmentID); err != nil {
		return false, "", 0, err
	}
	if err := db.RebuildSegmentCourseEligibilityProjectionTx(ctx, tx, segmentID); err != nil {
		return false, "", 0, err
	}
	if err := syncPublishedCourseProjectionAccessTx(ctx, tx, segmentID); err != nil {
		return false, "", 0, err
	}
	if metadata == nil {
		metadata = map[string]any{}
	}
	if _, ok := metadata["visibility"]; !ok {
		metadata["visibility"] = "user_visible"
	}
	if _, ok := metadata["source"]; !ok {
		metadata["source"] = "segment_publish"
	}
	if _, ok := metadata["entity_name"]; !ok {
		metadata["entity_name"] = name
	}
	metadataJSON, err := json.Marshal(metadata)
	if err != nil {
		return false, "", 0, fmt.Errorf("marshal publish recalculation metadata: %w", err)
	}
	scope := SegmentRecalculationScope{
		SegmentID:       segmentID,
		OwnerUserID:     ownerID,
		IncludeAllUsers: true,
		OperationID:     operationID,
	}
	reason := "segment publish recompute"
	idempotencyKey := segmentRecalculationIdempotencyKey(scope, reason)
	runID, total, err := seedSegmentRecalculationRunTx(ctx, tx, actorID, scope, reason, idempotencyKey, metadataJSON)
	if err != nil {
		return false, "", 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, "", 0, fmt.Errorf("commit publish segment tx: %w", err)
	}
	return true, runID, total, nil
}

func (db *DB) publishSegmentTx(ctx context.Context, tx pgx.Tx, segmentID, actorID string, isAdmin bool, sourceActivityPublishConfirmed bool) (bool, string, string, error) {
	if err := ensureSegmentPublishAllowedTx(ctx, tx, segmentID); err != nil {
		return false, "", "", err
	}
	query := `
		SELECT s.created_by::text, s.name, s.source_activity_id::text,
		       s.source_activity_publish_confirmed_segment_version_id::text,
		       sv.id::text
		FROM segments s
		JOIN LATERAL (
			SELECT id
			FROM segment_versions
			WHERE segment_id = s.id
			  AND matching_contract_key = CASE
			      WHEN s.course_kind = 'checkpoint_sequence' THEN 'checkpoint_sequence_v1'
			      ELSE 'course_gps_v1'
			  END
			  AND matching_contract_version = 1
			  AND validity_basis <> 'rollback_retired'
			  AND (valid_from_at IS NULL OR valid_from_at <= NOW())
			  AND (valid_until_at IS NULL OR NOW() < valid_until_at)
			ORDER BY COALESCE(valid_from_at, '-infinity'::timestamptz) DESC,
			         version_number DESC
			LIMIT 1
		) sv ON true
		WHERE s.id = $1
		  AND s.visibility IN ('private', 'shared')`
	args := []any{segmentID}
	if !isAdmin {
		query += " AND s.created_by = $2"
		args = append(args, actorID)
	}
	query += " FOR UPDATE OF s"

	var ownerID, name string
	var sourceActivityID, confirmedVersionID, activeVersionID *string
	if err := tx.QueryRow(ctx, query, args...).Scan(&ownerID, &name, &sourceActivityID, &confirmedVersionID, &activeVersionID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, "", "", nil
		}
		return false, "", "", fmt.Errorf("load segment publish state: %w", err)
	}

	needsConfirmationUpdate := false
	if sourceActivityID != nil && activeVersionID != nil {
		intersects, err := sourceActivityIntersectsActivePrivacyZonesTx(ctx, tx, ownerID, *sourceActivityID)
		if err != nil {
			return false, "", "", err
		}
		if intersects && (confirmedVersionID == nil || *confirmedVersionID != *activeVersionID) {
			if !sourceActivityPublishConfirmed {
				return false, "", "", ErrSegmentPublishPrivacyConfirmationRequired
			}
			needsConfirmationUpdate = true
		}
	}

	if needsConfirmationUpdate {
		_, err := tx.Exec(ctx, `
			UPDATE segments
			SET visibility = 'public',
			    access_scope_id = NULL,
			    source_activity_publish_confirmed_at = NOW(),
			    source_activity_publish_confirmed_by = $2,
			    source_activity_publish_confirmed_segment_version_id = $3
			WHERE id = $1
		`, segmentID, actorID, activeVersionID)
		if err != nil {
			return false, "", "", fmt.Errorf("publish segment: %w", err)
		}
		return true, ownerID, name, nil
	}

	if _, err := tx.Exec(ctx, `UPDATE segments SET visibility = 'public', access_scope_id = NULL WHERE id = $1`, segmentID); err != nil {
		return false, "", "", fmt.Errorf("publish segment: %w", err)
	}
	return true, ownerID, name, nil
}

func sourceActivityIntersectsActivePrivacyZonesTx(ctx context.Context, q Querier, userID, activityID string) (bool, error) {
	var intersects bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM activities a
			JOIN activity_tracks t ON t.activity_id = a.id
			JOIN user_privacy_zones z ON z.user_id = a.user_id
			WHERE a.id = $2
			  AND a.user_id = $1
			  AND z.is_active = true
			  AND t.track_full IS NOT NULL
			  AND ST_Intersects(
			      t.track_full,
			      CASE
			          WHEN z.zone_type = 'polygon' AND z.polygon IS NOT NULL THEN z.polygon
			          ELSE ST_Buffer(z.center::geography, z.radius_m)::geometry
			      END
			  )
		)
	`, userID, activityID).Scan(&intersects)
	if err != nil {
		return false, fmt.Errorf("check source activity privacy-zone intersection: %w", err)
	}
	return intersects, nil
}

func ensureSegmentPublishAllowedTx(ctx context.Context, tx pgx.Tx, segmentID string) error {
	var routeDerived bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM route_course_publications
			WHERE course_segment_id = $1
			  AND publication_state = 'published'
		)
	`, segmentID).Scan(&routeDerived); err != nil {
		return fmt.Errorf("check route-derived segment publish: %w", err)
	}
	if routeDerived {
		return fmt.Errorf("%w: route-derived courses must be published through route publication", ErrRoutePublicationValidation)
	}
	return nil
}
