package garmin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

var (
	// ErrUnreadable means that the file holds no recording that can be read.
	ErrUnreadable = errors.New("the file holds no readable recording")
	// ErrReadingTooLong means that reading the file was given up.
	ErrReadingTooLong = errors.New("reading the file took too long")
)

// Recording is the file of one activity of Garmin Connect.
type Recording struct {
	ActivityID int64
	TypeKey    string // Garmin's activity type
	Name       string
	Data       []byte
	// WantedSince is when the account asked for it although it was deleted, or
	// zero.
	WantedSince time.Time
}

// RecordingImporter imports single recordings. An activity that already stands
// for one stays as it is, and a deleted one does not come back.
type RecordingImporter struct {
	DB       *database.DB
	Service  *importer.Service
	Files    shadowfs.ShadowFS // nil without a store for originals
	ReadTime time.Duration     // the longest that reading a file may take
}

// Import returns the activity that stands for the recording and whether it is
// new. For a deleted one it returns importer.ErrDeletedRecording or
// importer.ErrLegsKept, for a file that cannot be imported ErrUnreadable or
// ErrReadingTooLong. Every other error says nothing about the file.
func (i RecordingImporter) Import(ctx context.Context, userID string, r Recording) (activityID string, created bool, err error) {
	sessions, format, err := i.read(ctx, r)
	if err != nil {
		return "", false, err
	}
	for _, data := range sessions {
		if data.Source == "" {
			data.Source = "Garmin"
		}
	}
	hash := recordingHash(r.Data)
	tracker := i.DB.NewImportTracker(ctx, userID, "garmin", "", nil, nil, model.ImportTypeActivity)
	tracker.Processing(ctx)
	tracker.SetFileHash(ctx, hash)
	meta := importer.ImportMetadata{
		SourcePlatform: "garmin", GarminActivityID: r.ActivityID, ConflictStrategy: importer.StrategySkip,
		PreserveExistingSport: true, SkipDeleted: true, WantedSince: r.WantedSince, KeepExisting: true,
	}
	var result importutil.ImportResult
	if len(sessions) > 1 {
		activityID, err = i.importMultisport(ctx, userID, sessions, r, hash, meta, tracker, &result)
	} else {
		activityID, err = i.importSingle(ctx, userID, sessions[0], r, format, hash, meta, tracker, &result)
	}
	noName := func() string { return "" }
	if err != nil && !result.SkipDeleted(ctx, tracker, err, noName) {
		tracker.Error(context.WithoutCancel(ctx), errors.New(importutil.SafeErrorReason(err)))
	}
	return activityID, result.Imported > 0, err
}

func (i RecordingImporter) importSingle(ctx context.Context, userID string, data *model.ActivityData, r Recording, format, hash string, meta importer.ImportMetadata, tracker *database.ImportTracker, result *importutil.ImportResult) (string, error) {
	meta.PlatformSport = reportedSport(r.TypeKey)
	meta.PlatformSport.Apply(data)
	meta.SaveOriginal = importer.RecordingStore(i.Files, userID, r.Name, hash, r.Data, importer.ActivitySchemaTagsInputFromData(format, "garmin", data))
	activity, err := i.Service.FinishActivity(ctx, userID, data, r.Data, format, r.Name, meta)
	if err != nil {
		return "", err
	}
	result.ReportActivity(context.WithoutCancel(ctx), tracker, activity, nil)
	return activity.ActivityID, nil
}

func (i RecordingImporter) importMultisport(ctx context.Context, userID string, sessions []*model.ActivityData, r Recording, hash string, meta importer.ImportMetadata, tracker *database.ImportTracker, result *importutil.ImportResult) (string, error) {
	meta.SaveOriginal = importer.RecordingStore(i.Files, userID, r.Name, hash, r.Data, importer.MultisportActivitySchemaTagsInput("fit", "garmin", sessions))
	recording, err := i.Service.ProcessMultisport(ctx, userID, sessions, r.Data, hash, "fit", r.Name, meta)
	if err != nil {
		return "", err
	}
	result.ReportMultisport(context.WithoutCancel(ctx), tracker, recording)
	return recording.ParentID, nil
}

// read parses the file. It gives up waiting after ReadTime, but cannot stop the
// parser.
func (i RecordingImporter) read(ctx context.Context, r Recording) ([]*model.ActivityData, string, error) {
	type parsed struct {
		sessions []*model.ActivityData
		format   string
		err      error
	}
	done := make(chan parsed, 1)
	dbaccount.Go(ctx, func(context.Context) {
		p := parsed{err: errors.New("the parser broke off")}
		defer func() {
			if broken := recover(); broken != nil {
				slog.Error("garmin: parser broke off", "error", fmt.Sprintf("%T", broken))
			}
			done <- p
		}()
		p.sessions, p.format, p.err = parseGarminActivityFile(r.Data, r.Name, nil)
	})
	limit := time.NewTimer(i.ReadTime)
	defer limit.Stop()
	select {
	case p := <-done:
		if p.err != nil {
			return nil, "", fmt.Errorf("%w: %w", ErrUnreadable, p.err)
		}
		if len(p.sessions) == 0 {
			return nil, "", ErrUnreadable
		}
		return p.sessions, p.format, nil
	case <-limit.C:
		return nil, "", ErrReadingTooLong
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
}
