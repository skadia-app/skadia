package garmin

import (
	"context"
	"errors"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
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
// importer.ErrLegsKept, for a file that cannot be imported
// importutil.ErrUnreadable or importutil.ErrReadingTooLong. Every other error says nothing about the file.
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
	tracker.SetStartedAt(ctx, sessions[0].StartedAt)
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

// read parses the file. It gives up waiting after ReadTime.
func (i RecordingImporter) read(ctx context.Context, r Recording) (sessions []*model.ActivityData, format string, err error) {
	format = importutil.DetectFormat(r.Data, r.Name)
	sessions, err = importutil.ReadWithin(ctx, i.ReadTime, func() ([]*model.ActivityData, error) {
		sessions, _, err := parseGarminActivityFile(r.Data, r.Name, nil)
		return sessions, err
	})
	return sessions, format, err
}
