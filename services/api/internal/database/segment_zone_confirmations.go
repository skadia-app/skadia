package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// confirmSegmentZoneOverlapTx checks the privacy zones and stores the
// confirmation for the active version.
func confirmSegmentZoneOverlapTx(ctx context.Context, tx pgx.Tx, segmentID, actorID string, confirmed bool) error {
	overlap, err := checkSegmentZoneOverlapTx(ctx, tx, segmentID, confirmed)
	if err != nil || !overlap {
		return err
	}
	return recordActiveSegmentZoneConfirmationTx(ctx, tx, segmentID, actorID)
}

// checkSegmentZoneOverlapTx guards every step that lets more people see a
// segment. It returns ErrSegmentPublishPrivacyConfirmationRequired when the
// source activity crosses an active privacy zone of the owner and this
// request does not confirm it. Earlier confirmations do not count: zones may
// have changed since. The result tells whether there is a confirmed overlap.
func checkSegmentZoneOverlapTx(ctx context.Context, tx pgx.Tx, segmentID string, confirmed bool) (bool, error) {
	var ownerID string
	var sourceActivityID *string
	if err := tx.QueryRow(ctx, `
		SELECT created_by::text, source_activity_id::text FROM segments WHERE id = $1
	`, segmentID).Scan(&ownerID, &sourceActivityID); err != nil {
		return false, fmt.Errorf("load segment for privacy zone check: %w", err)
	}
	if sourceActivityID == nil {
		return false, nil
	}
	intersects, err := sourceActivityIntersectsActivePrivacyZonesTx(ctx, tx, ownerID, *sourceActivityID)
	if err != nil || !intersects {
		return false, err
	}
	if !confirmed {
		return false, ErrSegmentPublishPrivacyConfirmationRequired
	}
	return true, nil
}

// recordActiveSegmentZoneConfirmationTx stores the confirmation for the version
// that is active now. A segment without an active version keeps none.
func recordActiveSegmentZoneConfirmationTx(ctx context.Context, tx pgx.Tx, segmentID, actorID string) error {
	var versionID *string
	if err := tx.QueryRow(ctx, `
		SELECT sv.id::text
		FROM segments s
		`+activeSegmentCourseVersionLateral("LEFT JOIN", "s.id", "s.course_kind", "NOW()", "id")+`
		WHERE s.id = $1
	`, segmentID).Scan(&versionID); err != nil {
		return fmt.Errorf("load active segment version: %w", err)
	}
	if versionID == nil {
		return nil
	}
	return recordSegmentZoneConfirmationTx(ctx, tx, segmentID, *versionID, actorID)
}

// recordSegmentZoneConfirmationTx stores that actorID confirmed publishing or
// sharing this version. The table is visible to the API only.
func recordSegmentZoneConfirmationTx(ctx context.Context, tx pgx.Tx, segmentID, versionID, actorID string) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO segment_zone_confirmations (segment_id, segment_version_id, confirmed_by)
		VALUES ($1, $2, $3)
		ON CONFLICT (segment_id) DO UPDATE SET
			segment_version_id = EXCLUDED.segment_version_id,
			confirmed_by = EXCLUDED.confirmed_by,
			confirmed_at = NOW()
	`, segmentID, versionID, actorID); err != nil {
		return fmt.Errorf("store segment privacy zone confirmation: %w", err)
	}
	return nil
}
