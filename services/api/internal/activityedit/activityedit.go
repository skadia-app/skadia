// Package activityedit applies the trims and splits of an activity: it derives
// the values of an edit window, records trims and splits, takes them back, and
// narrows freshly parsed data to the window an activity covers.
//
// Edits are non-destructive. The stored streams keep the whole recording;
// every trim and split is an activity_edits row, and the activity row holds
// the values of the window those rows leave. The window values come from
// editor.WindowMetrics, the derivation a reprocess and an import replay
// (Narrow), so neither changes them. The governed totals of the window
// (distance, elevation, moving time and the speeds) are file values with
// origin edited and go through the value decision write path
// (ApplyActivityTotalsTx); the other window values are written directly.
//
// The functions taking a transaction expect the caller to hold the locks.
// Lock order of trim and split, outer to inner:
//
//	activity_postprocess:<id>  AcquireActivityPostProcessLock (session lock;
//	                           serializes against a reprocess and an import,
//	                           which replay the recorded windows, and against
//	                           other edits)
//	  fusion:<user>            split only, never waits (the second part may
//	                           join a recording group)
//	  activity_streams:<id>    WithActivityStreamsLock, for a split
//	                           WithFusionAndActivityStreamsLock (the one
//	                           transaction that writes window, audit rows and
//	                           totals)
//	    value transition row   LockValueTransitionTx (split in one step only)
//	      activities row, activity_value_decisions rows
//	                           ApplyActivityTotalsTx in the same transaction
//	                           (it takes the stream lock again, which is
//	                           re-entrant within the transaction)
//
// Every writer of decision rows holds the activity's stream lock, so the
// window update of the activity row before ApplyActivityTotalsTx cannot
// deadlock with another decision writer. Nothing inside the transaction opens
// another pool transaction on the same activity; the caller passes the returned
// change to AfterTotalsChange after the commit.
package activityedit

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Errors of an edit whose activity changed since the caller read it.
var (
	// ErrOriginalReplaced: the activity's original file changed between
	// loading it and locking the stream (a re-import).
	ErrOriginalReplaced = errors.New("the original file was replaced while it was read")
	// ErrAltitudeStateChanged: the stored altitude became elevation model
	// altitude after the caller checked it.
	ErrAltitudeStateChanged = errors.New("the stored altitude changed while the switch-back ran")
	// ErrImportPending: the import of the activity has not finished.
	ErrImportPending = errors.New("activity import is still pending")
	// ErrOriginalChanged: the activity or its recording changed meanwhile.
	ErrOriginalChanged = errors.New("original changed during recompute")
)

// editActivity is what trim and split read of the edited activity inside
// their transaction.
type editActivity struct {
	userID             string
	startedAt          time.Time
	endedAt            *time.Time
	title              *string
	sportType, subType string
	kind               model.RecordingKind
}

// loadEditActivityTx reads the edited activity in tx
// (database.ErrActivityNotFound when it is gone).
func loadEditActivityTx(ctx context.Context, q database.Querier, activityID string) (editActivity, error) {
	var a editActivity
	err := q.QueryRow(ctx, `
		SELECT user_id::text, started_at, ended_at, title, COALESCE(sport_type, ''), COALESCE(sub_type, ''),
		       `+database.MergedActivitySQL("activities")+`
		FROM activities WHERE id = $1`, activityID).
		Scan(&a.userID, &a.startedAt, &a.endedAt, &a.title, &a.sportType, &a.subType, &a.kind.Merged)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, database.ErrActivityNotFound
	}
	if err != nil {
		return a, fmt.Errorf("load activity: %w", err)
	}
	a.kind = model.NewRecordingKind(a.kind.Merged, a.sportType)
	return a, nil
}

// Resolve the selected bounds using the original timer and transitions if
// available. Keep the current edges for a split of an already trimmed row.
func editBasisTx(ctx context.Context, tx pgx.Tx, userID, id string, t *database.RecordingTiming) (editor.Timing, database.ReprocessOriginal, error) {
	var none database.ReprocessOriginal
	current, err := database.LockReprocessInfoTx(ctx, tx, userID, id)
	if errors.Is(err, database.ErrRecordingParentChanged) {
		return editor.Timing{}, none, ErrOriginalReplaced
	}
	if err != nil {
		return editor.Timing{}, none, err
	}
	if current == nil {
		return editor.Timing{}, none, ErrOriginalChanged
	}
	if current.ImportPending {
		return editor.Timing{}, none, ErrImportPending
	}
	if t != nil {
		if t.SourceID == id {
			if current.ReprocessOriginal != t.Identity {
				return editor.Timing{}, none, ErrOriginalReplaced
			}
		} else {
			if current.FileID != "" || current.ParentFileID != "" {
				return editor.Timing{}, none, ErrOriginalReplaced
			}
			if err := t.CheckTx(ctx, tx, userID); err != nil {
				return editor.Timing{}, none, err
			}
		}
	}
	if t == nil || t.Window.Start.IsZero() {
		window, events, err := database.LoadActivityWindowTx(ctx, tx, userID, id)
		return editor.Timing{Window: window, Events: events}, current.ReprocessOriginal, err
	}
	return t.Timing, current.ReprocessOriginal, nil
}
