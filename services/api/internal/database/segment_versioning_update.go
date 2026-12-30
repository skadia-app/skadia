package database

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func updatePreviousSegmentVersionEndTx(ctx context.Context, tx pgx.Tx, segmentID string, prev *segmentTimelineVersion, newStart time.Time) error {
	if prev == nil {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE segment_versions
		SET valid_until_at = $3
		WHERE segment_id = $1 AND id = $2
	`, segmentID, prev.ID, newStart); err != nil {
		return segmentVersioningPgError("update previous segment version end", err)
	}
	return nil
}

func updateTargetSegmentVersionTx(ctx context.Context, tx pgx.Tx, segmentID, targetID string, newStart time.Time, startChanged, noteSet bool, noteValue *string) error {
	if startChanged && noteSet {
		if _, err := tx.Exec(ctx, `
			UPDATE segment_versions
			SET valid_from_at = $3,
			    valid_from = ($3 AT TIME ZONE 'UTC')::date,
			    validity_basis = 'editor_asserted',
			    change_note = $4
			WHERE segment_id = $1 AND id = $2
		`, segmentID, targetID, newStart, noteValue); err != nil {
			return segmentVersioningPgError("update segment version start and note", err)
		}
		return nil
	}
	if startChanged {
		if _, err := tx.Exec(ctx, `
			UPDATE segment_versions
			SET valid_from_at = $3,
			    valid_from = ($3 AT TIME ZONE 'UTC')::date,
			    validity_basis = 'editor_asserted'
			WHERE segment_id = $1 AND id = $2
		`, segmentID, targetID, newStart); err != nil {
			return segmentVersioningPgError("update segment version start", err)
		}
		return nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE segment_versions
		SET change_note = $3
		WHERE segment_id = $1 AND id = $2
	`, segmentID, targetID, noteValue); err != nil {
		return fmt.Errorf("update segment version note: %w", err)
	}
	return nil
}

func applySegmentVersionStartAndNoteTx(ctx context.Context, tx pgx.Tx, segmentID string, target segmentTimelineVersion, prev *segmentTimelineVersion, newStart time.Time, startChanged, noteSet bool, noteValue *string) error {
	if !startChanged {
		return updateTargetSegmentVersionTx(ctx, tx, segmentID, target.ID, newStart, false, noteSet, noteValue)
	}
	// Preserve the non-overlap exclusion constraint: moving earlier shortens
	// the predecessor first (or extends it inside a gap before oldStart), then
	// extends the target; moving later shortens the target first, then extends
	// the predecessor.
	if newStart.Before(*target.ValidFromAt) {
		if err := updatePreviousSegmentVersionEndTx(ctx, tx, segmentID, prev, newStart); err != nil {
			return err
		}
		return updateTargetSegmentVersionTx(ctx, tx, segmentID, target.ID, newStart, true, noteSet, noteValue)
	}
	if err := updateTargetSegmentVersionTx(ctx, tx, segmentID, target.ID, newStart, true, noteSet, noteValue); err != nil {
		return err
	}
	return updatePreviousSegmentVersionEndTx(ctx, tx, segmentID, prev, newStart)
}

func (db *DB) applySegmentVersionStartChangeTx(
	ctx context.Context,
	tx pgx.Tx,
	segmentID, userID string,
	target segmentTimelineVersion,
	prev *segmentTimelineVersion,
	parsed parsedSegmentVersionUpdate,
	noteChanged bool,
	now time.Time,
	privacyZoneConfirmed bool,
) (*string, error) {
	before, err := LoadSegmentVersionSnapshotTx(ctx, tx, segmentID)
	if err != nil {
		return nil, err
	}
	if err := applySegmentVersionStartAndNoteTx(ctx, tx, segmentID, target, prev, parsed.startAt, true, noteChanged, parsed.noteValue); err != nil {
		return nil, err
	}
	affectedFrom, affectedUntil := affectedVersionStartChangeInterval(*target.ValidFromAt, parsed.startAt, prev)
	return db.finishSegmentTimelineChangeTx(ctx, tx, segmentTimelineChangeInput{
		CheckCourseZone: true, PrivacyZoneConfirmed: privacyZoneConfirmed,
		Now:             now,
		SegmentID:       segmentID,
		ActorUserID:     userID,
		OperationID:     uuid.NewString(),
		Operation:       "validity_update",
		Reason:          "validity_update",
		Before:          before,
		AffectedFromAt:  &affectedFrom,
		AffectedUntilAt: &affectedUntil,
		Recalculate:     true,
	})
}

func lockEditableSegmentVersionTx(ctx context.Context, tx pgx.Tx, segmentID, versionID, userID, requestedState string) (segmentTimelineVersion, *segmentTimelineVersion, time.Time, error) {
	current, editState, now, err := lockOwnerSegmentWithStateTx(ctx, tx, segmentID, userID, requestedState)
	if err != nil {
		return segmentTimelineVersion{}, nil, time.Time{}, err
	}
	if err := checkSegmentVersionEditable(current, editState); err != nil {
		return segmentTimelineVersion{}, nil, time.Time{}, err
	}
	timeline, err := loadSegmentVersionTimelineTx(ctx, tx, segmentID, false)
	if err != nil {
		return segmentTimelineVersion{}, nil, time.Time{}, err
	}
	target, prev, found := findSegmentVersionInTimeline(timeline, versionID)
	if !found {
		return segmentTimelineVersion{}, nil, time.Time{}, ErrSegmentNotFound
	}
	return target, prev, now, nil
}

// UpdateSegmentVersion changes the start day and/or note of one version of a
// segment owned by userID. Changing the start also adjusts the previous
// version's end (closing any gap), recalculates affected efforts, records a
// revision and runs the privacy zone course check.
func (db *DB) UpdateSegmentVersion(ctx context.Context, segmentID, versionID, userID string, update *model.SegmentVersionUpdate) (*model.UpdatedSegment, error) {
	return db.updateSegmentVersion(ctx, segmentID, versionID, userID, update, SegmentEffortAttempts)
}

func (db *DB) updateSegmentVersion(ctx context.Context, segmentID, versionID, userID string, update *model.SegmentVersionUpdate, attempts int) (*model.UpdatedSegment, error) {
	if update == nil {
		return nil, fmt.Errorf("%w: update body is required", ErrSegmentValidation)
	}
	return db.mutateSegmentTimeline(ctx, segmentID, userID, attempts, func(tx pgx.Tx) (*string, error) {
		target, prev, now, err := lockEditableSegmentVersionTx(ctx, tx, segmentID, versionID, userID, update.State)
		if err != nil {
			return nil, err
		}

		parsed, err := parseSegmentVersionUpdate(update)
		if err != nil {
			return nil, err
		}
		if parsed.hasStart {
			if err := validateSegmentVersionStartMove(target, prev, parsed.startAt, now); err != nil {
				return nil, err
			}
		}

		startChanged := parsed.hasStart && !parsed.startAt.Equal(*target.ValidFromAt)
		noteChanged := parsed.noteSet && !equalStringPtr(target.ChangeNote, parsed.noteValue)

		if startChanged {
			return db.applySegmentVersionStartChangeTx(ctx, tx, segmentID, userID, target, prev, parsed, noteChanged, now, update.PrivacyZoneConfirmed)
		}
		if noteChanged {
			return nil, applySegmentVersionStartAndNoteTx(ctx, tx, segmentID, target, prev, time.Time{}, false, true, parsed.noteValue)
		}
		return nil, nil
	})
}
