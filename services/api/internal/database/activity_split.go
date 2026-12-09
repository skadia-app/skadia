package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// SplitAltitudeState is what a split of an activity has to know about its
// elevation: a split copies the stored rows into the second part, which has
// no original file and so can never leave elevation model altitude again.
type SplitAltitudeState struct {
	// ModelAltitude: the stored altitude is elevation model altitude, or a
	// transition to the elevation model is pending. A plain split is
	// refused; the split in one step restores the recorded altitude first.
	ModelAltitude bool
	// HasOriginal: an original with stream points is stored (the recorded
	// altitude can be restored from it, and the elevation model applied).
	HasOriginal bool
	// PendingSplit is the split in one step that is pending for the
	// activity (nil for none).
	PendingSplit *ValueTransitionSplit
	// PendingSwitchBack: an elevation transition away from the elevation
	// model (to file or recording, or a clear) is pending. A split in one
	// step would apply the model to part 1 again against that request.
	PendingSwitchBack bool
}

// SplitAltitudeStateTx reads the SplitAltitudeState of an activity. The
// caller holds the activity's stream lock so the answer stays valid for its
// transaction. ErrActivityNotFound when the activity is gone.
func SplitAltitudeStateTx(ctx context.Context, q Querier, activityID string) (SplitAltitudeState, error) {
	facts, err := GetDEMAvailabilityFacts(ctx, q, activityID)
	if err != nil {
		return SplitAltitudeState{}, err
	}
	st := SplitAltitudeState{ModelAltitude: facts.Applied, HasOriginal: facts.HasOriginal}
	var splitAt *time.Time
	var splitID *string
	err = q.QueryRow(ctx, `
		SELECT split_at, split_activity_id::text
		FROM activity_value_transitions
		WHERE activity_id = $1 AND metric = $2 AND target_source = $3 AND failed_code IS NULL`,
		activityID, string(valuecheck.MetricElevation), string(valuecheck.SourceDEM)).Scan(&splitAt, &splitID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return SplitAltitudeState{}, fmt.Errorf("read pending elevation model transition: %w", err)
	default:
		st.ModelAltitude = true
		st.PendingSplit = transitionSplit(splitAt, splitID)
	}
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM activity_value_transitions
			WHERE activity_id = $1 AND metric = $2 AND failed_code IS NULL
			  AND target_source IS DISTINCT FROM $3)`,
		activityID, string(valuecheck.MetricElevation), string(valuecheck.SourceDEM)).Scan(&st.PendingSwitchBack); err != nil {
		return SplitAltitudeState{}, fmt.Errorf("read pending elevation transition: %w", err)
	}
	return st, nil
}

// SplitDoneTx reports whether the split with the second part newActivityID
// was carried out on the activity: its audit row is stored (it stays when
// the second part is deleted later).
func SplitDoneTx(ctx context.Context, q Querier, activityID, newActivityID string) (bool, error) {
	var done bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM activity_edits
			WHERE activity_id = $1 AND edit_type = 'split' AND edit_data->>'new_activity_id' = $2)`,
		activityID, newActivityID).Scan(&done); err != nil {
		return false, fmt.Errorf("read split audit row: %w", err)
	}
	return done, nil
}
