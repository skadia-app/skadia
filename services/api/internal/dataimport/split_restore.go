package dataimport

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Account archives carry the originals and the edit history, but no stream
// rows. Rebuild completed splits before the stream-only jobs run. Unfinished
// parts are owned by the resumable recording import.
func (e *Engine) restoreSplitStreams(ctx context.Context, userID string, idMap *IDMap, result *ImportResult) error {
	imported := idMap.NewIDSet()
	rows, err := e.DB.Query(ctx, `SELECT DISTINCT a.id::text FROM activities a
		JOIN activity_edits e ON e.activity_id=a.id AND e.user_id=a.user_id
		WHERE a.user_id=$1 AND a.id=ANY($2::uuid[]) AND a.import_pending_hash IS NULL AND e.edit_type=$3`,
		userID, slices.Collect(maps.Keys(imported)), editor.AuditEditSplit)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}

	db := &database.DB{Pool: e.DB}
	reader := &importutil.RecordingReader{DB: db, ShadowFS: e.ShadowFS, MaxBytes: maxDataBytes}
	groups, err := groupSplitParts(ctx, db, userID, ids, imported, result)
	if err != nil {
		return err
	}
	// Parse each recording once, and retain only one recording at a time.
	for _, g := range groups {
		recording, err := reader.ReadSplitRecording(ctx, userID, g.source)
		if err != nil {
			if ctx.Err() != nil || transientRecordingRead(err) {
				return err
			}
			result.warnFailure(fmt.Sprintf("could not read original for %d split activities", len(g.ids)), err)
			continue
		}
		if err := g.restore(ctx, db, userID, recording, result); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// Both the file store and the metadata lookup can wrap system errors.
// A missing local file also satisfies net.Error on some platforms.
func transientRecordingRead(err error) bool {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, importutil.ErrReprocessParse) {
		return false
	}
	return database.IsTransientDBError(err)
}

type splitGroup struct {
	source *database.RecordingTiming
	ids    []string
}

func groupSplitParts(ctx context.Context, db *database.DB, userID string, ids []string, imported map[string]bool, result *ImportResult) (map[string]*splitGroup, error) {
	groups := make(map[string]*splitGroup)
	missing := 0
	for _, id := range ids {
		source, err := activityedit.RestoredSource(ctx, db, userID, id)
		if err != nil {
			if ctx.Err() != nil || database.IsTransientDBError(err) {
				return nil, err
			}
			result.warnFailure("could not resolve split recording", err)
			continue
		}
		if source == nil || !imported[source.SourceID] {
			missing++
			continue
		}
		g := groups[source.SourceID]
		if g == nil {
			g = &splitGroup{source: source}
			groups[source.SourceID] = g
		}
		if g.source.Identity != source.Identity {
			missing++
			continue
		}
		g.ids = append(g.ids, id)
	}
	if missing > 0 {
		result.Warnings = append(result.Warnings, fmt.Sprintf("No matching original for %d split activities. Their points could not be restored.", missing))
	}
	return groups, ctx.Err()
}

func (g *splitGroup) restore(ctx context.Context, db *database.DB, userID string, recording *model.ActivityData, result *ImportResult) error {
	for _, id := range g.ids {
		if err := restoreSplitPart(ctx, db, userID, id, g.source, recording); err != nil {
			if ctx.Err() != nil || database.IsTransientDBError(err) {
				return err
			}
			result.warnFailure("could not restore split activity points", err)
		}
	}
	return nil
}

func restoreSplitPart(ctx context.Context, db *database.DB, userID, id string, source *database.RecordingTiming, recording *model.ActivityData) error {
	unlock, err := db.AcquireActivityPostProcessLocks(ctx, []string{id, source.SourceID})
	if err != nil {
		return err
	}
	defer unlock()
	var change database.TotalsChange
	err = db.WithActivityStreamsLock(ctx, id, func(tx pgx.Tx) error {
		streams, start, end, err := restoredPoints(ctx, tx, userID, id, source, recording)
		if err != nil || len(streams) == 0 {
			return err
		}
		state, _, err := db.ReapplyDEMToParsedStreamsTx(ctx, tx, id, streams)
		if err != nil {
			return err
		}
		if err := db.ReplaceStreamsTx(ctx, tx, id, streams); err != nil {
			return err
		}
		if err := database.ReplaceTimerEventsTx(ctx, tx, id, recording.Events, start, end); err != nil {
			return err
		}
		if err := db.ReplaceTrackWithinTx(ctx, tx, id, userID, recording, activitytime.Window{Start: start, End: end}); err != nil {
			return err
		}
		change, err = db.ApplyActivityTotalsTx(ctx, tx, id, database.TotalsOptions{
			DEMStream: state, AltitudeRewritten: state != database.DEMStreamUnchanged, DerivedFollows: true,
		})
		return err
	})
	if err != nil {
		return err
	}
	return db.AfterTotalsChange(ctx, change)
}

// The first part retains the whole recording. A later part keeps its cut
// before trims, so discarding a trim can still reveal the hidden points.
func restoredPoints(ctx context.Context, tx pgx.Tx, userID, id string, source *database.RecordingTiming, recording *model.ActivityData) ([]model.StreamPoint, time.Time, time.Time, error) {
	var start, end time.Time
	info, err := database.LockReprocessInfoTx(ctx, tx, userID, id)
	if err != nil {
		return nil, start, end, err
	}
	if info == nil || info.ImportPending {
		return nil, start, end, activityedit.ErrOriginalChanged
	}
	if stored, err := database.HasStreamPointsTx(ctx, tx, id); err != nil || stored {
		return nil, start, end, err
	}
	if err := source.CheckRestoredSourceTx(ctx, tx, userID); err != nil {
		return nil, start, end, err
	}
	edits, err := database.ListActivityWindowEditsTx(ctx, tx, id, userID)
	if err != nil {
		return nil, start, end, err
	}
	cut, err := activityedit.SplitWindow(edits)
	if err != nil {
		return nil, start, end, err
	}
	first := id == source.SourceID
	if !first && cut.To == nil {
		limit, err := legacyPartEnd(ctx, tx, userID, id, info.ReprocessOriginal, edits, cut)
		if err != nil {
			return nil, start, end, err
		}
		cut.To = &limit
	}
	if cut.To == nil || first != (cut.From == nil) || !first && (info.FileID != "" || info.ParentFileID != "") {
		return nil, start, end, activityedit.ErrOriginalChanged
	}
	points := cut.Filter(recording.Streams)
	if len(points) < 2 {
		return nil, start, end, editor.ErrWindowTooFewPoints
	}
	if first {
		// DEM correction replaces altitude pointers. Keep the original unchanged
		// for every sibling, including points exactly on a cut.
		return slices.Clone(recording.Streams), start, end, nil
	}
	return points, *cut.From, *cut.To, nil
}

// Legacy splits omitted part_end. A subsequent trim may have hidden the
// original end of the part, which discarding that trim will bring back.
func legacyPartEnd(ctx context.Context, tx pgx.Tx, userID, id string, recording database.ReprocessOriginal, edits []editor.AuditEdit, cut editor.Window) (time.Time, error) {
	original, err := database.StoredTrimOriginal(edits, recording)
	if err != nil {
		return time.Time{}, err
	}
	if original != nil {
		if w := original.Window(); w.End.After(w.Start) && cut.Contains(w.Start) && cut.Contains(w.End) {
			return w.End, nil
		}
	}
	window, _, err := database.LoadActivityWindowTx(ctx, tx, userID, id)
	return window.End, err
}
