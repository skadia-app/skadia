package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
)

// An edit can precede the first replay of an old recording. Recover its
// timing directly from the recording when available. Part two retains its
// own evidence and a reference to the source activity, never ownership of
// the same file. A later source replacement must not retime the split.
func (h *Handler) loadEditTiming(ctx context.Context, userID, id string, allowStored bool) (*database.RecordingTiming, error) {
	seen := map[string]bool{}
	var expectedFile, expectedHash string
	for !seen[id] {
		seen[id] = true
		info, err := h.DB.GetActivityReprocessInfo(ctx, id)
		if err != nil {
			return nil, err
		}
		if info == nil || info.UserID != userID {
			return nil, nil
		}
		if info.ImportPending {
			return nil, errReprocessPending
		}
		if info.FileID != "" || info.ParentFileID != "" {
			if expectedFile != "" && expectedFile != info.FileID && expectedFile != info.ParentFileID ||
				expectedHash != "" && expectedHash != info.FileHash {
				return nil, nil
			}
			if info.SportType == "multisport" {
				return nil, nil
			}
			identity := &database.RecordingTiming{SourceID: id, Identity: info.ReprocessOriginal}
			orig, err := h.loadRecomputeOriginal(ctx, id, userID)
			if err != nil {
				// Unavailable bytes need not prevent an edit. Store the
				// identity even now so replay can retry the same file.
				if !allowStored || errors.Is(err, errReprocessPending) || errors.Is(err, errReprocessChanged) || ctx.Err() != nil {
					return nil, err
				}
				slog.Warn("edit: using stored timing while original is unavailable", "activity_id", id, "error", err)
				return identity, nil
			}
			if orig.info.ReprocessOriginal != info.ReprocessOriginal {
				return nil, errReprocessChanged
			}
			if orig.sidecar != nil {
				return nil, nil
			}
			identity.Timing = editor.ParsedTiming(orig.data)
			return identity, nil
		}
		edits, err := h.DB.ListActivityWindowEdits(ctx, id, userID)
		if err != nil {
			return nil, err
		}
		var source struct {
			Part     int     `json:"part"`
			ID       string  `json:"original_activity_id"`
			SourceID string  `json:"source_activity_id"`
			File     *string `json:"source_file_id"`
			Hash     string  `json:"source_hash"`
		}
		for _, e := range edits {
			if e.Type == editor.AuditEditSplit {
				if err := json.Unmarshal(e.Data, &source); err != nil {
					return nil, err
				}
				if source.Part == 2 {
					break
				}
			}
		}
		if source.Part != 2 || uuid.Validate(source.ID) != nil {
			return nil, nil
		}
		id = source.ID
		if uuid.Validate(source.SourceID) == nil {
			id = source.SourceID
		}
		// Legacy audit rows omitted the identity. New rows distinguish
		// that case from a known fileless split with an empty file ID.
		if source.File != nil && *source.File == "" {
			return nil, nil
		}
		if expectedFile == "" && source.File != nil {
			expectedFile, expectedHash = *source.File, source.Hash
		}
	}
	return nil, fmt.Errorf("cyclic split source")
}

// Resolve the selected bounds using the original timer and transitions if
// available. Keep the current edges for a split of an already trimmed row.
func editBasisTx(ctx context.Context, tx pgx.Tx, userID, id string, t *database.RecordingTiming) (editor.Timing, database.ReprocessOriginal, error) {
	var none database.ReprocessOriginal
	current, err := database.LockReprocessInfoTx(ctx, tx, userID, id)
	if errors.Is(err, database.ErrRecordingParentChanged) {
		return editor.Timing{}, none, errOriginalReplaced
	}
	if err != nil {
		return editor.Timing{}, none, err
	}
	if current == nil {
		return editor.Timing{}, none, errReprocessChanged
	}
	if current.ImportPending {
		return editor.Timing{}, none, errReprocessPending
	}
	if t != nil {
		if t.SourceID == id {
			if current.ReprocessOriginal != t.Identity {
				return editor.Timing{}, none, errOriginalReplaced
			}
		} else {
			if current.FileID != "" || current.ParentFileID != "" {
				return editor.Timing{}, none, errOriginalReplaced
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

// discardTrimsTx is untrimTx followed by the track, which shows the regained
// range again.
func (h *Handler) discardTrimsTx(ctx context.Context, tx pgx.Tx, activityID, userID string) (bool, database.TotalsChange, error) {
	trimmed, _, err := database.ActivityEditWindow(ctx, tx, activityID, userID)
	if err != nil {
		return false, database.TotalsChange{}, err
	}
	discarded, ch, err := h.untrimTx(ctx, tx, activityID, userID)
	if err != nil || !discarded {
		return false, database.TotalsChange{}, err
	}
	return true, ch, h.DB.FollowEditWindowTx(ctx, tx, activityID, userID, database.TrackSource{ActivityID: activityID, Window: trimmed})
}

// untrimTx removes the recorded trims of an activity and gives it back
// the range its splits leave. The values stored before the first trim apply as
// they are unless a later split cut into them; otherwise the retained points
// of that range provide them. A following replay of the original file, when
// there is one, refines the result, but the discard does not depend on it.
// The caller holds the post-process lock and the stream lock and passes the
// change to AfterTotalsChange.
func (h *Handler) untrimTx(ctx context.Context, tx pgx.Tx, activityID, userID string) (bool, database.TotalsChange, error) {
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
	window, err := splitWindow(edits)
	if err != nil {
		return false, none, fmt.Errorf("resolve split window: %w", err)
	}
	if err := database.DeleteTrimRecordsTx(ctx, tx, activityID, userID); err != nil {
		return false, none, err
	}
	if original != nil {
		if w := original.Window(); window.Contains(w.Start) && window.Contains(w.End) {
			ch, err := h.DB.RestoreTrimOriginalTx(ctx, tx, activityID, original)
			if err != nil {
				return false, none, err
			}
			if err := h.storeUntrimmedTx(ctx, tx, activityID, info.RecordingKind, window.Within(w), original.NormalizedPW == nil); err != nil {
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
	ch, err := h.restoreWindowTx(ctx, tx, activityID, info, window, timing)
	if err != nil {
		return false, none, err
	}
	return true, ch, nil
}

// storeUntrimmedTx derives the values of a window that its trim record does not
// hold: the aerobic decoupling and, if asked, the normalized power.
func (h *Handler) storeUntrimmedTx(ctx context.Context, tx pgx.Tx, activityID string, kind model.RecordingKind, window editor.Window, normalizedPower bool) error {
	streams, err := h.DB.GetStreamPointsTx(ctx, tx, activityID)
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
func (h *Handler) restoreWindowTx(ctx context.Context, tx pgx.Tx, activityID string, info *database.ReprocessInfo, window editor.Window, timing editor.Timing) (database.TotalsChange, error) {
	var none database.TotalsChange
	streams, err := h.DB.GetStreamPointsTx(ctx, tx, activityID)
	if err != nil {
		return none, err
	}
	window = window.Within(timing.Window)
	window.FillPower(streams, info.RecordingKind)
	points := window.Filter(streams)
	totals, err := windowTotals(points, info.SportType, info.SubType)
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
	return h.applyWindowTotals(ctx, tx, activityID, points, totals)
}

// A discarded trim leaves the old bounds on the activity row until the
// metrics replay. For a split with a verified source, rebuild the wider
// window from its own retained points without restoring part one's stream.
func (r *activityRecompute) restoreSplitWindow(ctx context.Context, info *database.ReprocessInfo, source *database.RecordingTiming) (bool, error) {
	db := r.h.DB
	window, _, err := database.ActivityEditWindow(ctx, db.Pool, r.activityID, r.userID)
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
	act, err := loadEditActivityTx(ctx, db.Pool, r.activityID)
	if err != nil {
		return false, err
	}
	if act.startedAt.Equal(*window.From) && act.endedAt != nil && act.endedAt.Equal(*window.To) {
		return false, nil
	}
	var change database.TotalsChange
	err = db.WithActivityStreamsLock(ctx, r.activityID, func(tx pgx.Tx) error {
		current, err := database.LockReprocessInfoTx(ctx, tx, r.userID, r.activityID)
		if err != nil {
			return err
		}
		if current == nil || current.ImportPending || current.ReprocessOriginal != info.ReprocessOriginal {
			return errReprocessChanged
		}
		if source != nil {
			if err := source.CheckTx(ctx, tx, r.userID); err != nil {
				return err
			}
		}
		change, err = r.h.restoreWindowTx(ctx, tx, r.activityID, current, window, timing)
		if err != nil || source == nil {
			return err
		}
		return database.ReplaceTimerEventsTx(ctx, tx, r.activityID, source.Events, *window.From, *window.To)
	})
	if err != nil {
		return false, err
	}
	return true, db.AfterTotalsChange(ctx, change)
}
