package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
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
			return nil, activityedit.ErrImportPending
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
				if !allowStored || errors.Is(err, activityedit.ErrImportPending) || errors.Is(err, activityedit.ErrOriginalChanged) || ctx.Err() != nil {
					return nil, err
				}
				slog.Warn("edit: using stored timing while original is unavailable", "activity_id", id, "error", err)
				return identity, nil
			}
			if orig.info.ReprocessOriginal != info.ReprocessOriginal {
				return nil, activityedit.ErrOriginalChanged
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
