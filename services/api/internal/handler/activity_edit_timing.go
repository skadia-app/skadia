package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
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
func editBasisTx(ctx context.Context, tx pgx.Tx, userID, id string, t *database.RecordingTiming) (editor.Timing, error) {
	current, err := database.LockReprocessInfoTx(ctx, tx, userID, id)
	if err != nil {
		return editor.Timing{}, err
	}
	if current == nil {
		return editor.Timing{}, errReprocessChanged
	}
	if current.ImportPending {
		return editor.Timing{}, errReprocessPending
	}
	if t != nil {
		if t.SourceID == id {
			if current.ReprocessOriginal != t.Identity {
				return editor.Timing{}, errOriginalReplaced
			}
		} else {
			if current.FileID != "" || current.ParentFileID != "" {
				return editor.Timing{}, errOriginalReplaced
			}
			if err := t.CheckTx(ctx, tx, userID); err != nil {
				return editor.Timing{}, err
			}
		}
	}
	if t == nil || t.Window.Start.IsZero() {
		window, events, err := database.LoadActivityWindowTx(ctx, tx, userID, id)
		return editor.Timing{Window: window, Events: events}, err
	}
	return t.Timing, nil
}

// A discarded trim leaves the old bounds on the activity row until the
// metrics replay. For a split with a verified source, rebuild the wider
// window from its own retained points without restoring part one's stream.
func (r *activityRecompute) restoreSplitWindow(ctx context.Context, info *database.ReprocessInfo, source *database.RecordingTiming) (bool, error) {
	db := r.h.DB
	edits, err := db.ListActivityWindowEdits(ctx, r.activityID, r.userID)
	if err != nil {
		return false, err
	}
	window, _, err := editor.ResolveWindow(edits)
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
		points, err := db.GetStreamPointsTx(ctx, tx, r.activityID)
		if err != nil {
			return err
		}
		points = window.Filter(points)
		totals, err := editor.WindowMetrics(points, current.SportType, current.SubType)
		if err != nil {
			return err
		}
		totals.ApplyTiming(window, timing)
		if source != nil {
			if err := database.ReplaceTimerEventsTx(ctx, tx, r.activityID, source.Events, totals.StartedAt, totals.EndedAt); err != nil {
				return err
			}
		}
		if err := applyWindowColumns(ctx, tx, r.activityID, totals, false); err != nil {
			return err
		}
		change, err = r.h.applyWindowTotals(ctx, tx, r.activityID, points, totals)
		return err
	})
	if err != nil {
		return false, err
	}
	return true, db.AfterTotalsChange(ctx, change)
}
