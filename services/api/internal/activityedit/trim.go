package activityedit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
)

// Errors of RecordTrimTx that describe a trim the caller asked for wrongly.
var (
	ErrTrimBoundsOrder   = errors.New("trim_start must be before trim_end")
	ErrTrimOutsideWindow = errors.New("trim bounds must lie inside the activity's current time range")
	ErrTrimOutsideSplit  = errors.New("trim bounds must lie inside the part of the recording this activity covers after its splits")
)

// TrimMode selects how RecordTrimTx relates a trim to the stored edits.
type TrimMode int

const (
	// TrimNarrow (trim endpoint): the bounds must lie inside the current
	// window (trims and splits), a nil bound keeps the current start or end,
	// and the trim is added to the stored ones.
	TrimNarrow TrimMode = iota
	// TrimReplace (editor draft): the draft is the source of the trim. The
	// bounds must lie inside the split window only, a nil bound is the split
	// window's bound (the recording's edge without a split), and the trim
	// replaces every stored trim. Without any bound the stored trims are
	// removed.
	TrimReplace
)

// RecordedAltitude is what a trim reads before its locks to derive the
// window's file elevation from the recorded altitude.
type RecordedAltitude struct {
	// DEM reports that the stored altitude was elevation model altitude.
	DEM bool
	// FileID is the original file and Points are its parsed stream points
	// while DEM; an empty FileID means the activity has no original with
	// stream points (no recorded altitude to derive from).
	FileID string
	Points []model.StreamPoint
}

// Trim is one trim of an activity to [Start, End] (see TrimMode for the
// bounds). Timing is the recording the activity was cut from, nil if unknown.
type Trim struct {
	ActivityID, UserID string
	Start, End         *time.Time
	Mode               TrimMode
	Altitude           RecordedAltitude
	Timing             *database.RecordingTiming
}

// trimElevationPoints returns the points the window's file elevation is
// derived from (windowFileTotals), checked in tx: the stored window points
// while they carry the recorded altitude; while the stored altitude is
// elevation model altitude, the window of the parsed original (the points a
// reprocess derives it from), or nil when there is no recorded altitude,
// which keeps the stored file elevation. ErrAltitudeStateChanged or
// ErrOriginalReplaced: alt no longer matches the stored state.
func trimElevationPoints(ctx context.Context, tx pgx.Tx, activityID string, window editor.Window, points []model.StreamPoint, alt RecordedAltitude) ([]model.StreamPoint, error) {
	dem, err := database.StoredAltitudeIsDEMTx(ctx, tx, activityID)
	if err != nil {
		return nil, err
	}
	switch {
	case !dem:
		return points, nil
	case !alt.DEM:
		return nil, ErrAltitudeStateChanged
	case alt.FileID == "":
		return nil, nil
	}
	var fileID *string
	if err := tx.QueryRow(ctx, `SELECT file_id::text FROM activities WHERE id = $1`, activityID).Scan(&fileID); err != nil {
		return nil, fmt.Errorf("load activity file: %w", err)
	}
	if fileID == nil || *fileID != alt.FileID {
		return nil, ErrOriginalReplaced
	}
	return window.Filter(alt.Points), nil
}

// RecordTrimTx records a trim inside the caller's stream-lock transaction and
// reports whether anything was written. The window columns, the audit record
// and the governed totals are written together. A trim that selects the same
// time window changes nothing and records nothing, so applying the same trim
// again is a no-op. Removing the trims (TrimReplace without bounds) restores
// the values from before the first trim (DiscardTrimsTx). While a split in one
// step of the activity is pending, every trim is refused with
// *database.SplitInProgressError: the split relies on the window it was
// requested for.
//
// The window's file elevation comes from the recorded altitude, as in a
// reprocess. ErrAltitudeStateChanged and ErrOriginalReplaced report that
// t.Altitude no longer matches the stored state.
func RecordTrimTx(ctx context.Context, db *database.DB, tx pgx.Tx, t Trim) (bool, database.TotalsChange, error) {
	activityID, userID, start, end, mode := t.ActivityID, t.UserID, t.Start, t.End, t.Mode
	var none database.TotalsChange
	if ps, err := database.PendingSplitTransition(ctx, tx, activityID); err != nil {
		return false, none, err
	} else if ps != nil {
		return false, none, &database.SplitInProgressError{Split: *ps}
	}
	activity, err := loadEditActivityTx(ctx, tx, activityID)
	if err != nil {
		return false, none, err
	}
	if activity.userID != userID {
		return false, none, fmt.Errorf("activity %s not found", activityID)
	}
	edits, err := database.ListActivityWindowEditsTx(ctx, tx, activityID, userID)
	if err != nil {
		return false, none, err
	}
	current, _, err := editor.ResolveWindow(edits)
	if err != nil {
		return false, none, fmt.Errorf("resolve current window: %w", err)
	}

	if mode == TrimReplace && start == nil && end == nil {
		removed, ch, err := DiscardTrimsTx(ctx, db, tx, activityID, userID)
		return removed, ch, err
	}

	basis, recording, err := editBasisTx(ctx, tx, userID, activityID, t.Timing)
	if err != nil {
		return false, none, err
	}
	original, err := database.StoredTrimOriginal(edits, recording)
	if err != nil {
		return false, none, err
	}
	// Without the recording itself, the values stored before the first trim
	// know the edges and the timer an earlier trim removed.
	parsed := t.Timing != nil && !t.Timing.Window.Start.IsZero()
	bounds := basis.Window
	if !parsed {
		bounds = activitytime.Window{}
		if original != nil {
			bounds = original.Window()
			basis.Window = bounds
		}
	}

	streams, err := db.GetStreamPointsTx(ctx, tx, activityID)
	if err != nil {
		return false, none, fmt.Errorf("load streams: %w", err)
	}

	var trimStart, trimEnd time.Time
	switch mode {
	case TrimNarrow:
		trimStart = activity.startedAt
		if start != nil {
			trimStart = *start
		}
		switch {
		case end != nil:
			trimEnd = *end
		case activity.endedAt != nil:
			trimEnd = *activity.endedAt
		default:
			trimEnd = time.Now()
		}
		if !trimStart.Before(trimEnd) {
			return false, none, ErrTrimBoundsOrder
		}
		if (current.From != nil && trimStart.Before(*current.From)) || (current.To != nil && trimEnd.After(*current.To)) {
			return false, none, ErrTrimOutsideWindow
		}
	case TrimReplace:
		limits, err := SplitWindow(edits)
		if err != nil {
			return false, none, fmt.Errorf("resolve split window: %w", err)
		}
		trimStart, trimEnd = windowEdges(limits, streams)
		if !bounds.Start.IsZero() {
			if limits.From == nil {
				trimStart = bounds.Start
			}
			if limits.To == nil {
				trimEnd = bounds.End
			}
		}
		if start != nil {
			trimStart = *start
		}
		if end != nil {
			trimEnd = *end
		}
		if !trimStart.Before(trimEnd) {
			return false, none, ErrTrimBoundsOrder
		}
		if (limits.From != nil && trimStart.Before(*limits.From)) || (limits.To != nil && trimEnd.After(*limits.To)) {
			return false, none, ErrTrimOutsideSplit
		}
	}

	trimWindow := editor.Window{From: &trimStart, To: &trimEnd}
	if parsed {
		trimWindow = trimWindow.Within(bounds)
	}
	trimWindow.FillPower(streams, activity.kind)
	points := trimWindow.Filter(streams)
	totals, err := windowTotals(streams, points, activity.sportType, activity.subType)
	if err != nil {
		return false, none, err
	}
	totals.ApplyTiming(trimWindow, basis)
	if activity.endedAt != nil && totals.StartedAt.Equal(activity.startedAt) && totals.EndedAt.Equal(*activity.endedAt) {
		return false, none, nil
	}
	if t.Timing != nil && !t.Timing.Window.Start.IsZero() && t.Timing.SourceID == activityID {
		if err := database.ReplaceTimerEventsTx(ctx, tx, activityID, basis.Events, time.Time{}, time.Time{}); err != nil {
			return false, none, err
		}
	}
	elevationPoints, err := trimElevationPoints(ctx, tx, activityID, trimWindow, points, t.Altitude)
	if err != nil {
		return false, none, err
	}

	// A reprocess replays the window from the audit records. Only the first
	// trim sees the values it replaces; later ones pass them on.
	if !slices.ContainsFunc(edits, func(e editor.AuditEdit) bool { return e.Type == editor.AuditEditTrim }) {
		if original, err = database.LoadTrimOriginalTx(ctx, tx, activityID, recording); err != nil {
			return false, none, err
		}
	}
	editData, err := database.TrimAuditData(totals.StartedAt, totals.EndedAt, original)
	if err != nil {
		return false, none, err
	}
	if mode == TrimReplace {
		if err := database.DeleteTrimRecordsTx(ctx, tx, activityID, userID); err != nil {
			return false, none, err
		}
	}
	ch, err := applyWindowEditTx(ctx, db, tx, activityID, userID, editor.AuditEditTrim, editData, elevationPoints, totals)
	if err != nil {
		return false, none, err
	}
	return true, ch, db.FollowEditWindowTx(ctx, tx, activityID, userID, database.TrackSource{ActivityID: activityID, Window: current})
}

// DiscardTrimsTx is untrimTx followed by the track, which shows the regained
// range again.
func DiscardTrimsTx(ctx context.Context, db *database.DB, tx pgx.Tx, activityID, userID string) (bool, database.TotalsChange, error) {
	trimmed, _, err := database.ActivityEditWindow(ctx, tx, activityID, userID)
	if err != nil {
		return false, database.TotalsChange{}, err
	}
	discarded, ch, err := untrimTx(ctx, db, tx, activityID, userID)
	if err != nil || !discarded {
		return false, database.TotalsChange{}, err
	}
	return true, ch, db.FollowEditWindowTx(ctx, tx, activityID, userID, database.TrackSource{ActivityID: activityID, Window: trimmed})
}

// untrimTx removes the recorded trims of an activity and gives it back
// the range its splits leave. The values stored before the first trim apply as
// they are unless a later split cut into them; otherwise the retained points
// of that range provide them. A following replay of the original file, when
// there is one, refines the result, but the discard does not depend on it.
// The caller holds the post-process lock and the stream lock and passes the
// change to AfterTotalsChange.
func untrimTx(ctx context.Context, db *database.DB, tx pgx.Tx, activityID, userID string) (bool, database.TotalsChange, error) {
	var none database.TotalsChange
	edits, err := database.ListActivityWindowEditsTx(ctx, tx, activityID, userID)
	if err != nil {
		return false, none, err
	}
	if !slices.ContainsFunc(edits, func(e editor.AuditEdit) bool { return e.Type == editor.AuditEditTrim }) {
		return false, none, nil
	}
	info, err := database.LockReprocessInfoTx(ctx, tx, userID, activityID)
	if err != nil {
		return false, none, err
	}
	if info == nil {
		return false, none, database.ErrActivityNotFound
	}
	original, err := database.StoredTrimOriginal(edits, info.ReprocessOriginal)
	if err != nil {
		return false, none, err
	}
	window, err := SplitWindow(edits)
	if err != nil {
		return false, none, fmt.Errorf("resolve split window: %w", err)
	}
	if err := database.DeleteTrimRecordsTx(ctx, tx, activityID, userID); err != nil {
		return false, none, err
	}
	if original != nil {
		if w := original.Window(); window.Contains(w.Start) && window.Contains(w.End) {
			ch, err := db.RestoreTrimOriginalTx(ctx, tx, activityID, original)
			if err != nil {
				return false, none, err
			}
			if err := storeUntrimmedTx(ctx, db, tx, activityID, info.RecordingKind, window.Within(w), original.NormalizedPW == nil); err != nil {
				return false, none, err
			}
			return true, ch, nil
		}
	}
	// The current row only knows the trimmed range, but keeps all events.
	_, events, err := database.LoadActivityWindowTx(ctx, tx, userID, activityID)
	if err != nil {
		return false, none, err
	}
	timing := editor.Timing{Events: events}
	if original != nil {
		timing.Window = original.Window()
	}
	ch, err := restoreWindowTx(ctx, db, tx, activityID, info, window, timing)
	if err != nil {
		return false, none, err
	}
	return true, ch, nil
}

// storeUntrimmedTx derives the values of a window that its trim record does not
// hold: the aerobic decoupling and, if asked, the normalized power.
func storeUntrimmedTx(ctx context.Context, db *database.DB, tx pgx.Tx, activityID string, kind model.RecordingKind, window editor.Window, normalizedPower bool) error {
	streams, err := db.GetStreamPointsTx(ctx, tx, activityID)
	if err != nil {
		return err
	}
	window.FillPower(streams, kind)
	points := window.Filter(streams)
	power, hasPower := pmc.PowerTotalsOf(points)
	if _, err := tx.Exec(ctx, `UPDATE activities SET
			aerobic_decoupling = $2,
			normalized_power_w = CASE WHEN $3 THEN NULLIF($4::float8, 0) ELSE normalized_power_w END
		WHERE id = $1`,
		activityID, enrichment.AerobicDecoupling(points), normalizedPower && hasPower, power.NormalizedW); err != nil {
		return fmt.Errorf("update values after a trim: %w", err)
	}
	return nil
}

// restoreWindowTx widens an activity to window again, using the retained
// stream points. timing holds what is known about the recording; its zero
// window leaves an open bound at the first or last point.
func restoreWindowTx(ctx context.Context, db *database.DB, tx pgx.Tx, activityID string, info *database.ReprocessInfo, window editor.Window, timing editor.Timing) (database.TotalsChange, error) {
	var none database.TotalsChange
	streams, err := db.GetStreamPointsTx(ctx, tx, activityID)
	if err != nil {
		return none, err
	}
	window = window.Within(timing.Window)
	window.FillPower(streams, info.RecordingKind)
	points := window.Filter(streams)
	totals, err := windowTotals(streams, points, info.SportType, info.SubType)
	if err != nil {
		return none, err
	}
	totals.ApplyTiming(window, timing)
	if err := applyWindowColumns(ctx, tx, activityID, totals, false); err != nil {
		return none, err
	}
	// Elevation model altitude is no recorded altitude: the stored file
	// elevation stays, as for a trim without an original.
	dem, err := database.StoredAltitudeIsDEMTx(ctx, tx, activityID)
	if err != nil {
		return none, err
	}
	if dem {
		points = nil
	}
	return applyWindowTotals(ctx, db, tx, activityID, points, totals)
}

// RestoreSplitWindow widens a part of a split again: a discarded trim leaves
// the old bounds on the activity row until the metrics replay. For a split with
// a verified source, it rebuilds the wider window from the part's own retained
// points without restoring part one's stream. It reports whether it wrote
// anything; the caller holds the post-process lock.
func RestoreSplitWindow(ctx context.Context, db *database.DB, userID, activityID string, info *database.ReprocessInfo, source *database.RecordingTiming) (bool, error) {
	window, _, err := database.ActivityEditWindow(ctx, db.Pool, activityID, userID)
	if err != nil || window.From == nil || window.To == nil {
		return false, err
	}
	var timing editor.Timing
	if source != nil {
		timing = source.Timing
		window = window.Within(timing.Window)
	} else {
		// The split audit preserves the exact outer bounds even if there is
		// no longer a recording from which to recover a wider timer.
		timing.Window.Start, timing.Window.End = *window.From, *window.To
	}
	act, err := loadEditActivityTx(ctx, db.Pool, activityID)
	if err != nil {
		return false, err
	}
	if act.startedAt.Equal(*window.From) && act.endedAt != nil && act.endedAt.Equal(*window.To) {
		return false, nil
	}
	var change database.TotalsChange
	err = db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		current, err := database.LockReprocessInfoTx(ctx, tx, userID, activityID)
		if err != nil {
			return err
		}
		if current == nil || current.ImportPending || current.ReprocessOriginal != info.ReprocessOriginal {
			return ErrOriginalChanged
		}
		if source != nil {
			if err := source.CheckTx(ctx, tx, userID); err != nil {
				return err
			}
		}
		change, err = restoreWindowTx(ctx, db, tx, activityID, current, window, timing)
		if err != nil || source == nil {
			return err
		}
		return database.ReplaceTimerEventsTx(ctx, tx, activityID, source.Events, *window.From, *window.To)
	})
	if err != nil {
		return false, err
	}
	return true, db.AfterTotalsChange(ctx, change)
}
