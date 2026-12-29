package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReverseSegment compares the editor's state only once the row lock is held.
// A waiting request sees any version committed by the previous writer.
func (db *DB) ReverseSegment(ctx context.Context, segmentID, actorUserID, expected string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		current, state, at, err := lockOwnerSegmentWithStateTx(ctx, tx, segmentID, actorUserID, expected)
		if err != nil {
			return err
		}
		switch {
		case current.mapLift:
			return ErrSegmentOSMLift
		case current.segmentType == SegmentTypeLap:
			return ErrLapSegmentCannotBeReversed
		case current.checkpoint:
			return fmt.Errorf("%w: checkpoint courses cannot be reversed", ErrSegmentValidation)
		case state.readOnly:
			return ErrSegmentVersionsReadOnly
		}
		if _, err := db.reverseActiveSegmentVersionAtTx(ctx, tx, segmentID, actorUserID, at); err != nil {
			return err
		}
		return nil
	})
}

func (db *DB) reverseActiveSegmentVersionAtTx(ctx context.Context, tx pgx.Tx, segmentID, actorUserID string, at time.Time) (string, error) {
	before, err := LoadSegmentVersionSnapshotTx(ctx, tx, segmentID)
	if err != nil {
		return "", err
	}
	// Swap uphill and downhill after capturing the before-snapshot and before
	// inserting the reversed version, so both the revision log and the new
	// version's eligibility_elevation_kind reflect the flipped course. Lifts
	// keep their default climb_type because users never chose it.
	if _, err := tx.Exec(ctx, `
		UPDATE segments
		SET climb_type = CASE climb_type
			WHEN 'bergauf' THEN 'bergab'
			WHEN 'bergab' THEN 'bergauf'
		END
		WHERE id = $1
		  AND segment_type <> 'lift'
		  AND climb_type IN ('bergauf', 'bergab')
	`, segmentID); err != nil {
		return "", fmt.Errorf("swap segment climb type on reverse: %w", err)
	}
	res, err := db.createSegmentFollowUpVersionTx(ctx, tx, segmentFollowUpVersionInput{
		SegmentID:           segmentID,
		ActorUserID:         actorUserID,
		Operation:           "reverse",
		Reason:              "reverse",
		Now:                 at,
		ValidFromAt:         at,
		Before:              before,
		ReverseTrack:        true,
		EquivalenceDecision: "new_group",
		Recalculate:         true,
	})
	if err != nil {
		return "", err
	}
	return res.VersionID, nil
}
