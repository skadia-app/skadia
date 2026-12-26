package activityedit

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
)

// RecordingSource follows split records to the activity owning the original.
// A later replacement must not retime a split or supply its points.
func RecordingSource(ctx context.Context, db *database.DB, userID, id string) (*database.RecordingTiming, error) {
	return recordingSource(ctx, db, userID, id, false)
}

// RestoredSource also accepts a completed part whose first part is waiting
// for the other parts to finish. Only the exact file and content hash named
// by the split can supply its points.
func RestoredSource(ctx context.Context, db *database.DB, userID, id string) (*database.RecordingTiming, error) {
	return recordingSource(ctx, db, userID, id, true)
}

func recordingSource(ctx context.Context, db *database.DB, userID, id string, restore bool) (*database.RecordingTiming, error) {
	seen := map[string]bool{}
	var expected splitIdentity
	for !seen[id] {
		seen[id] = true
		info, err := db.GetActivityReprocessInfo(ctx, id)
		if err != nil {
			return nil, err
		}
		if info == nil || info.UserID != userID {
			return nil, nil
		}
		if info.ImportPending && !expected.canSupplyPending(info, restore) {
			return nil, ErrImportPending
		}
		if info.FileID != "" || info.ParentFileID != "" {
			if !expected.matches(info) {
				return nil, nil
			}
			return &database.RecordingTiming{SourceID: id, Identity: info.ReprocessOriginal}, nil
		}
		edits, err := db.ListActivityWindowEdits(ctx, id, userID)
		if err != nil {
			return nil, err
		}
		id, err = expected.next(edits)
		if err != nil || id == "" {
			return nil, err
		}
	}
	return nil, fmt.Errorf("cyclic split source")
}

type splitIdentity struct{ file, hash string }

func (s splitIdentity) canSupplyPending(info *database.ReprocessInfo, restore bool) bool {
	return restore && s.file != "" && info.FileID == s.file && len(s.hash) == 2*sha256.Size && s.hash == info.FileHash
}

func (s splitIdentity) matches(info *database.ReprocessInfo) bool {
	return info.SportType != "multisport" && (s.file == "" || s.file == info.FileID || s.file == info.ParentFileID) && (s.hash == "" || s.hash == info.FileHash)
}

// Legacy audit rows omitted the identity. New rows distinguish that case
// from a known fileless split with an empty file ID.
func (s *splitIdentity) next(edits []editor.AuditEdit) (string, error) {
	for _, e := range edits {
		if e.Type != editor.AuditEditSplit {
			continue
		}
		var source editor.SplitRecord
		if err := json.Unmarshal(e.Data, &source); err != nil {
			return "", err
		}
		if source.Part != 2 {
			continue
		}
		if source.SourceFileID != nil {
			if *source.SourceFileID == "" {
				return "", nil
			}
			if s.file == "" {
				s.file, s.hash = *source.SourceFileID, source.SourceHash
			}
		}
		id := cmp.Or(source.SourceActivityID, source.OriginalActivityID)
		if uuid.Validate(id) != nil {
			return "", nil
		}
		return id, nil
	}
	return "", nil
}
