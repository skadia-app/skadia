package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// PublishSegmentAndSeedRecalculationRun makes a private or shared segment
// public and queues matching for all users. The result is false if the segment
// is public already. The run ID is empty for lifts imported from map data,
// because there is nothing to match.
func (db *DB) PublishSegmentAndSeedRecalculationRun(ctx context.Context, segmentID, actorID string, isAdmin bool, operationID string, privacyZoneConfirmed bool, metadata map[string]any) (bool, string, error) {
	if strings.TrimSpace(operationID) == "" {
		return false, "", fmt.Errorf("%w: operation_id is required", ErrSegmentValidation)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return false, "", fmt.Errorf("begin publish segment tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	scope := SegmentRecalculationScope{
		SegmentID:   segmentID,
		Audience:    SegmentViewers,
		OperationID: operationID,
	}
	reason := "segment publish recompute"
	idempotencyKey := segmentRecalculationOperationKey(scope, reason)
	// A repeated request must not publish again what was withdrawn since.
	if runID, _, err := segmentRecalculationRunByKeyTx(ctx, tx, idempotencyKey); err != nil || runID != "" {
		return runID != "", runID, err
	}
	published, name, err := db.publishSegmentTx(ctx, tx, segmentID, actorID, isAdmin, privacyZoneConfirmed)
	if err != nil {
		return false, "", err
	}
	if !published {
		return false, "", nil
	}
	now, err := currentDBTimeTx(ctx, tx)
	if err != nil {
		return false, "", err
	}
	if _, err := syncActiveSegmentVersionEligibilitySnapshotTx(ctx, tx, segmentID, now); err != nil {
		return false, "", err
	}
	if err := db.RebuildSegmentCourseEligibilityProjectionTx(ctx, tx, segmentID); err != nil {
		return false, "", err
	}
	importedLift, err := IsImportedLift(ctx, tx, segmentID)
	if err != nil {
		return false, "", err
	}
	if importedLift {
		if err := tx.Commit(ctx); err != nil {
			return false, "", fmt.Errorf("commit publish segment tx: %w", err)
		}
		return true, "", nil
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
		return false, "", fmt.Errorf("marshal publish recalculation metadata: %w", err)
	}
	runID, _, err := seedSegmentRecalculationRunTx(ctx, tx, actorID, scope, reason, idempotencyKey, metadataJSON)
	if err != nil {
		return false, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, "", fmt.Errorf("commit publish segment tx: %w", err)
	}
	return true, runID, nil
}

func (db *DB) publishSegmentTx(ctx context.Context, tx pgx.Tx, segmentID, actorID string, isAdmin bool, privacyZoneConfirmed bool) (bool, string, error) {
	if err := authorizeSegmentExposureTx(ctx, tx, segmentID, actorID, isAdmin); err != nil {
		return false, "", err
	}
	if err := ensureSegmentPublishAllowedTx(ctx, tx, segmentID); err != nil {
		return false, "", err
	}
	var name string
	if err := tx.QueryRow(ctx, `
		SELECT s.name
		FROM segments s
		`+activeSegmentCourseVersionLateral("JOIN", "s.id", "s.course_kind", "NOW()", "id")+`
		WHERE s.id = $1
		  AND s.visibility IN ('private', 'shared')
	`, segmentID).Scan(&name); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, "", nil
		}
		return false, "", fmt.Errorf("load segment publish state: %w", err)
	}
	if err := setSegmentAccessTx(ctx, tx, []string{segmentID}, "public", nil); err != nil {
		return false, "", err
	}
	if err := confirmSegmentZoneOverlapTx(ctx, tx, segmentID, actorID, privacyZoneConfirmed); err != nil {
		return false, "", err
	}
	return true, name, nil
}

// ensureSegmentPublishAllowedTx keeps courses made from a route behind the
// review of the route: they can be published here only if the state published
// last from the route was public, that is after they were withdrawn.
func ensureSegmentPublishAllowedTx(ctx context.Context, tx pgx.Tx, segmentID string) error {
	var audience string
	if err := tx.QueryRow(ctx, `
		SELECT visibility_snapshot
		FROM route_course_publications
		WHERE course_segment_id = $1
		  AND publication_state = 'published'
		ORDER BY created_at DESC, id DESC
		LIMIT 1
	`, segmentID).Scan(&audience); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("check route-derived segment publish: %w", err)
	}
	if audience != "public" {
		return fmt.Errorf("%w: route-derived courses must be published through route publication", ErrRoutePublicationValidation)
	}
	return nil
}
