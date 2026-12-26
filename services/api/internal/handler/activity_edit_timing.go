package handler

import (
	"context"
	"errors"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
)

// An edit can precede the first replay of an old recording. Recover its
// timing directly from the recording when available. Part two retains its
// own evidence and a reference to the source activity, never ownership of
// the same file. A later source replacement must not retime the split.
func (h *Handler) loadEditTiming(ctx context.Context, userID, id string, allowStored bool) (*database.RecordingTiming, error) {
	identity, err := activityedit.RecordingSource(ctx, h.DB, userID, id)
	if err != nil || identity == nil {
		return nil, err
	}
	id = identity.SourceID
	orig, err := h.loadRecomputeOriginal(ctx, id, userID)
	if err != nil {
		// Unavailable bytes need not prevent an edit. Store the
		// identity even now so replay can retry the same file.
		if !allowStored || errors.Is(err, activityedit.ErrImportPending) || errors.Is(err, activityedit.ErrOriginalChanged) || ctx.Err() != nil {
			return nil, err
		}
		slog.Warn("edit: using stored timing while original is unavailable", "activity_id", id, "error", err)
		return identity, nil
	}
	if orig.info.ReprocessOriginal != identity.Identity {
		return nil, activityedit.ErrOriginalChanged
	}
	if orig.sidecar != nil {
		return nil, nil
	}
	identity.Timing = editor.ParsedTiming(orig.data)
	return identity, nil
}
