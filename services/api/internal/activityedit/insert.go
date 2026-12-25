package activityedit

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// InsertTrimmed inserts the activity of a recording trimmed to window. The row
// with the values of the part and the trim that explains them commit together,
// so the whole recording never shows and a resumed import finds the trim. As
// with any other trim, the caller stores the points of the whole recording, and
// discarding the trim brings its values back. A window that contains the whole
// recording inserts it without a trim. parentID is that of the multisport
// recording, empty for an activity of its own.
func InsertTrimmed(ctx context.Context, db *database.DB, userID string, recording *model.ActivityData, parentID string, window editor.Window) (*model.Activity, error) {
	part, err := Narrow(recording, window, recording.SportType, recording.SubType, false)
	if err != nil {
		return nil, fmt.Errorf("trim new activity: %w", err)
	}
	if !part.Partial {
		if parentID != "" {
			return db.InsertActivityWithParent(ctx, userID, recording, parentID)
		}
		return db.InsertActivity(ctx, userID, recording)
	}
	var inserted *model.Activity
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if parentID != "" {
			inserted, err = db.InsertActivityWithParentTx(ctx, tx, userID, part, parentID)
		} else {
			inserted, err = db.InsertActivityTx(ctx, tx, userID, part)
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE activities SET has_edits = true WHERE id = $1`, inserted.ID); err != nil {
			return fmt.Errorf("mark new activity as edited: %w", err)
		}
		return insertTrimOf(ctx, tx, inserted.ID, userID, part, database.NewTrimOriginal(recording))
	})
	if err != nil {
		return nil, err
	}
	return inserted, nil
}

// insertTrimOf records the trim that makes an activity show part.
func insertTrimOf(ctx context.Context, q database.Querier, activityID, userID string, part *model.ActivityData, original *database.TrimOriginal) error {
	editData, err := database.TrimAuditData(part.StartedAt, part.EndedAt, original)
	if err != nil {
		return fmt.Errorf("encode trim of new activity: %w", err)
	}
	return insertWindowEdit(ctx, q, activityID, userID, editor.AuditEditTrim, editData)
}

// NewPart is one of the activities a recording is divided into when it is
// imported.
type NewPart struct {
	Recording        *model.ActivityData // the whole recording with the details of this activity
	Cut              editor.Window       // the part of it (CutAt)
	Trim             *editor.Window      // what the activity shows, nil for the whole part
	StravaActivityID int64               // 0 without one
}

// InsertedPart is the activity of a NewPart. Its Strava ID stays with another
// activity if IDTaken is set.
type InsertedPart struct {
	*model.Activity
	IDTaken bool
}

// CutAt returns the parts between consecutive splits of a recording.
func CutAt(splits ...time.Time) []editor.Window {
	cuts := make([]editor.Window, len(splits)+1)
	for i := range splits {
		cuts[i].To, cuts[i+1].From = &splits[i], &splits[i]
	}
	return cuts
}

// narrowed returns the values of the whole part and those that the activity
// shows. Only the first part owns the file of the recording.
func (p NewPart) narrowed(first bool) (whole, shown *model.ActivityData, err error) {
	r := p.Recording
	if whole, err = Narrow(r, p.Cut, r.SportType, r.SubType, false); err != nil {
		return nil, nil, fmt.Errorf("cut: %w", err)
	}
	shown = whole
	if p.Trim != nil {
		if shown, err = Narrow(r, *p.Trim, r.SportType, r.SubType, false); err != nil {
			return nil, nil, fmt.Errorf("trim: %w", err)
		}
	}
	if !first {
		whole.FileHash, shown.FileHash = "", ""
	}
	return whole, shown, nil
}

// InsertParts inserts the activities of a divided recording in one transaction,
// with everything the service lists for them. They have the records of a split
// by hand (SplitTx) from the last part to the first, so every later step treats
// them like one: the first keeps the file and the points of the whole recording,
// the others name it as their source. The caller stores their points.
func InsertParts(ctx context.Context, db *database.DB, userID string, parts []NewPart) ([]InsertedPart, error) {
	if len(parts) < 2 {
		return nil, fmt.Errorf("a recording cannot be divided into %d parts", len(parts))
	}
	whole, shown := make([]*model.ActivityData, len(parts)), make([]*model.ActivityData, len(parts))
	for i, p := range parts {
		var err error
		if whole[i], shown[i], err = p.narrowed(i == 0); err != nil {
			return nil, fmt.Errorf("part %d of the recording: %w", i+1, err)
		}
	}
	inserted := make([]InsertedPart, len(parts))
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if slices.ContainsFunc(parts, func(p NewPart) bool { return p.Recording.IsCommute }) {
			// The flag also assigns its system tag.
			if err := database.LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
				return err
			}
		}
		for i, p := range parts {
			var err error
			if inserted[i], err = insertPartTx(ctx, db, tx, userID, p, whole[i], shown[i]); err != nil {
				return fmt.Errorf("part %d of the recording: %w", i+1, err)
			}
			if i == 0 {
				continue
			}
			if err := insertCutTx(ctx, tx, userID, *p.Cut.From, whole[i].EndedAt, inserted[0].ID, inserted[i].ID, parts[0].Recording.FileHash); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return inserted, nil
}

// insertPartTx inserts the activity of a part and the trim that explains what it
// shows.
func insertPartTx(ctx context.Context, db *database.DB, tx pgx.Tx, userID string, p NewPart, whole, shown *model.ActivityData) (part InsertedPart, err error) {
	if part.Activity, err = db.InsertActivityTx(ctx, tx, userID, shown); err != nil {
		return part, err
	}
	if err := tx.QueryRow(ctx, `
		UPDATE activities a SET has_edits = true, title = NULLIF($3, ''), strava_activity_id = CASE
			WHEN $4::bigint > 0 AND NOT EXISTS (SELECT 1 FROM activities o WHERE o.user_id = $2 AND o.strava_activity_id = $4) THEN $4 END
		WHERE id = $1 AND user_id = $2
		RETURNING $4 > 0 AND strava_activity_id IS NULL`,
		part.ID, userID, p.Recording.Title, p.StravaActivityID).Scan(&part.IDTaken); err != nil {
		return part, fmt.Errorf("describe activity: %w", err)
	}
	if p.Trim == nil {
		return part, nil
	}
	original := database.NewTrimOriginal(whole)
	original.Listed = nil // nothing tells the values of the untrimmed part
	return part, insertTrimOf(ctx, tx, part.ID, userID, shown, original)
}

// insertCutTx records that a later part from at to end was split off the first.
func insertCutTx(ctx context.Context, tx pgx.Tx, userID string, at, end time.Time, first, later, hash string) error {
	text := at.UTC().Format(time.RFC3339Nano)
	if err := insertSplit(ctx, tx, first, userID, editor.SplitRecord{SplitAt: text, Part: 1, NewActivityID: later}); err != nil {
		return err
	}
	return insertSplit(ctx, tx, later, userID, editor.SplitRecord{
		SplitAt: text, Part: 2, OriginalActivityID: first, PartEnd: &end,
		SourceFileID: new(""), SourceHash: hash, SourceActivityID: first,
	})
}

// LaterPart returns the rows of an activity that was split off a recording: the
// points and timer transitions of its cut, the recording device and the sensors.
// Laps and all other rows stay with the first part, as in SplitTx.
func LaterPart(recording *model.ActivityData, cut editor.Window) (*model.ActivityData, error) {
	part, err := Narrow(recording, cut, recording.SportType, recording.SubType, false)
	if err != nil {
		return nil, fmt.Errorf("cut later part: %w", err)
	}
	return &model.ActivityData{
		StartedAt: recording.StartedAt, Streams: part.Streams,
		Events:          database.TimerEventsDuring(recording.Events, part.StartedAt, part.EndedAt),
		RecordingDevice: recording.RecordingDevice, Sensors: recording.Sensors,
	}, nil
}
