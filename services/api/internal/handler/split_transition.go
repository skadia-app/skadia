package handler

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// valueTransitionCodeSplitInvalid is the failed_code of a split in one step
// whose split point the activity no longer allows (its window or stream
// changed since the request).
const valueTransitionCodeSplitInvalid = "split_invalid"

// splitKeepDEMDecision is the elevation decision a split in one step keeps
// on the activity while it restores the recorded altitude: the user's
// elevation model choice, stored as its dem_unavailable fallback until the
// model is applied to part 1 again.
var splitKeepDEMDecision = database.UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceDEM}

// runSplitTransition carries out the split in one step of an activity whose
// stored altitude is (or is about to become) elevation model altitude. The
// transition is the activity's elevation transition to dem with
// item.Split. Three steps, each idempotent and resumable after a crash:
//
//  1. While the stored altitude is elevation model altitude, restore the
//     recorded altitude from the original file (restoreRecordedAltitude);
//     the dem decision stays as its dem_unavailable fallback.
//  2. Split at item.Split.At with today's split (splitActivityTx); part 2 is
//     created as item.Split.NewActivityID with the recorded altitude and no
//     decisions. The split's audit row marks the step done.
//  3. Apply the elevation model to part 1 (runDEMApplyTransition).
//
// Every write re-checks the transition under the stream lock
// (LockValueTransitionTx), so a later request for the activity's elevation
// supersedes the split between two steps. A failure of step 3 leaves part 1
// with the recorded altitude and the dem_unavailable fallback (or, when
// step 1 had nothing to restore, its previous decision) and the failed code
// of the elevation model transition.
func runSplitTransition(ctx context.Context, h *Handler, item database.ValueTransition) database.TransitionResult {
	done, err := database.SplitDoneTx(ctx, h.DB.Pool, item.ActivityID, item.Split.NewActivityID)
	if err != nil {
		return database.TransitionResult{Err: err}
	}
	var restore *database.AltitudeRestore
	if !done {
		var res *database.TransitionResult
		restore, res = h.restoreAltitudeForSplit(ctx, item)
		if res != nil {
			return *res
		}
		if res := h.splitForTransition(ctx, item); res != nil {
			res.AltitudeRestore = restore
			return *res
		}
	} else {
		// The earlier run may have stopped before the follow-up steps.
		h.rebuildPart2Heatmap(ctx, item.UserID, item.Split.NewActivityID)
	}
	res := runDEMApplyTransition(ctx, h, item)
	res.AltitudeRestore = restore
	return res
}

// restoreAltitudeForSplit is step 1 of runSplitTransition. It returns how
// the altitude was restored (nil when it was not elevation model altitude)
// or the transition's result when the step failed.
func (h *Handler) restoreAltitudeForSplit(ctx context.Context, item database.ValueTransition) (*database.AltitudeRestore, *database.TransitionResult) {
	dem, err := database.StoredAltitudeIsDEMTx(ctx, h.DB.Pool, item.ActivityID)
	if err != nil {
		return nil, &database.TransitionResult{Err: err}
	}
	if !dem {
		return nil, nil
	}
	if err := h.DB.ValueTransitionCurrent(ctx, item); err != nil {
		return nil, &database.TransitionResult{Err: err, Superseded: errors.Is(err, database.ErrValueTransitionSuperseded)}
	}
	orig, res := h.loadSwitchBackOriginal(ctx, item.ActivityID)
	if res != nil {
		return nil, res
	}
	restore, ch, err := h.restoreRecordedAltitude(ctx, item, splitKeepDEMDecision, orig)
	if err != nil {
		r := restoreFailureResult(err)
		return nil, &r
	}
	h.afterAltitudeRestore(ctx, item, orig, restore, ch)
	return restore, nil
}

// splitForTransition is step 2 of runSplitTransition: the split under the
// stream lock and the transition's row lock. It returns nil when the split
// is stored (now or by an earlier run), else the transition's result. A
// stored altitude that became elevation model altitude again since step 1
// (a reprocess re-applies it to the dem fallback) is transient: the retry
// restores it first.
func (h *Handler) splitForTransition(ctx context.Context, item database.ValueTransition) *database.TransitionResult {
	s := activitySplit{
		activityID:  item.ActivityID,
		userID:      item.UserID,
		newID:       item.Split.NewActivityID,
		splitAt:     item.Split.At,
		splitAtText: item.Split.At.UTC().Format(time.RFC3339Nano),
	}
	var ch1, ch2 database.TotalsChange
	split := false
	// The split holds the post-process lock outside the stream lock like the
	// split endpoint (lock order: activity_edit_ops.go), so a reprocess
	// replays the finished split.
	unlock, err := h.DB.AcquireActivityPostProcessLock(ctx, item.ActivityID)
	if err != nil {
		return &database.TransitionResult{Err: err}
	}
	s.timing, err = h.loadEditTiming(ctx, item.UserID, item.ActivityID, true)
	if err != nil {
		unlock()
		return &database.TransitionResult{Err: err}
	}
	err = h.DB.WithActivityStreamsLock(ctx, item.ActivityID, func(tx pgx.Tx) error {
		ch1, ch2, split = database.TotalsChange{}, database.TotalsChange{}, false
		if err := database.LockWorkshopAssignmentsTx(ctx, tx, item.UserID); err != nil {
			return err
		}
		if err := database.LockValueTransitionTx(ctx, tx, item); err != nil {
			return err
		}
		done, err := database.SplitDoneTx(ctx, tx, item.ActivityID, item.Split.NewActivityID)
		if err != nil || done {
			return err
		}
		dem, err := database.StoredAltitudeIsDEMTx(ctx, tx, item.ActivityID)
		if err != nil {
			return err
		}
		if dem {
			return errAltitudeStateChanged
		}
		ch1, ch2, err = h.splitActivityTx(ctx, tx, s)
		split = err == nil
		return err
	})
	unlock()
	var rejected *splitRejection
	switch {
	case err == nil:
	case errors.Is(err, database.ErrValueTransitionSuperseded):
		return &database.TransitionResult{Err: err, Superseded: true}
	case errors.Is(err, database.ErrActivityNotFound):
		// Deleted meanwhile: its transition rows are gone with it.
		return &database.TransitionResult{}
	case errors.As(err, &rejected):
		return &database.TransitionResult{FailedCode: valueTransitionCodeSplitInvalid, Err: err, Permanent: true}
	default:
		return &database.TransitionResult{Err: err}
	}
	if split {
		h.afterSplit(ctx, s, ch1, ch2)
	}
	return nil
}
