package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

// Privacy zones and segments. A zone change locks the zones of the account and
// then, if they grow, all of its segments. A step that shows an existing
// segment to more people or changes its course locks the row of that segment
// first and reads the zones after that. A step that creates a visible segment
// has no row to lock yet and shares the lock of the zones instead, before it
// writes anything (lockZonesForNewSegmentTx). So whichever comes second sees
// the result of the first.

func lockPrivacyZonesTx(ctx context.Context, tx pgx.Tx, userID string, exclusive bool) error {
	lock := "pg_advisory_xact_lock_shared"
	if exclusive {
		lock = "pg_advisory_xact_lock"
	}
	if _, err := tx.Exec(ctx, `SELECT `+lock+`($1)`, dbutil.AdvisoryLockKey("privacy_zones:"+userID)); err != nil {
		return fmt.Errorf("lock privacy zones: %w", err)
	}
	return nil
}

// lockZonesForNewSegmentTx keeps the zones of the owner as they are until a
// new segment is stored and checked by confirmSegmentZoneOverlapTx. It comes
// before the first write: creating a segment also locks rows that all accounts
// share, and nobody may hold those while waiting for a zone.
func lockZonesForNewSegmentTx(ctx context.Context, tx pgx.Tx, ownerID, visibility string) error {
	if visibility == "private" {
		return nil
	}
	return lockPrivacyZonesTx(ctx, tx, ownerID, false)
}

// authorizeSegmentExposureTx locks a segment for a step that shows it to more
// people or changes its course. Only the owner may do that. An admin gets the
// same answer for every segment of others: if it depended on the zones, moving
// a segment step by step would reveal their border.
func authorizeSegmentExposureTx(ctx context.Context, tx pgx.Tx, segmentID, actorID string, isAdmin bool) error {
	var ownerID string
	var mapLift bool
	if err := tx.QueryRow(ctx, `
		SELECT s.created_by::text, `+importedLiftSQL("s")+`
		FROM segments s
		WHERE s.id = $1
		FOR UPDATE
	`, segmentID).Scan(&ownerID, &mapLift); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSegmentNotFound
		}
		return fmt.Errorf("lock segment: %w", err)
	}
	if ownerID != actorID && (!isAdmin || !mapLift) {
		return ErrSegmentNotAuthorized
	}
	return nil
}

// confirmSegmentZoneOverlapTx guards every step that shows a segment to more
// people or changes the course of a visible one. It runs as the last step of
// the transaction, when the new state is stored. If the segment lies in an
// active privacy zone of its owner, this request has to confirm it; otherwise
// the result is ErrSegmentPublishPrivacyConfirmationRequired. Earlier
// confirmations do not count: zones may have changed since.
func confirmSegmentZoneOverlapTx(ctx context.Context, tx pgx.Tx, segmentID, actorID string, confirmed bool) error {
	var overlap bool
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(s.visibility, 'public') <> 'private'
		   AND NOT `+importedLiftSQL("s")+`
		   AND skadia_segment_touches(s.id, skadia_privacy_zones_geom(s.created_by))
		FROM segments s
		WHERE s.id = $1
	`, segmentID).Scan(&overlap); err != nil {
		return fmt.Errorf("check segment against privacy zones: %w", err)
	}
	if !overlap {
		return nil
	}
	if !confirmed {
		return ErrSegmentPublishPrivacyConfirmationRequired
	}
	// Stored for the version people see now, or the latest one if the segment
	// only applies later. The table is visible to the API only.
	if _, err := tx.Exec(ctx, `
		INSERT INTO segment_zone_confirmations (segment_id, segment_version_id, confirmed_by)
		SELECT s.id,
		       COALESCE(sv.id, (SELECT id FROM segment_versions WHERE segment_id = s.id ORDER BY version_number DESC LIMIT 1)),
		       $2
		FROM segments s
		`+activeSegmentCourseVersionLateral("LEFT JOIN", "s.id", "s.course_kind", "clock_timestamp()", "id")+`
		WHERE s.id = $1
		ON CONFLICT (segment_id) DO UPDATE SET
			segment_version_id = EXCLUDED.segment_version_id,
			confirmed_by = EXCLUDED.confirmed_by,
			confirmed_at = NOW()
	`, segmentID, actorID); err != nil {
		return fmt.Errorf("store segment privacy zone confirmation: %w", err)
	}
	return nil
}
