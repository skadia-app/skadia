package importer

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// RecordingExistsError means that an activity already stands for the recording
// and that the import left it as it is. See ImportMetadata.Create.
type RecordingExistsError struct{ ActivityID string }

func (e *RecordingExistsError) Error() string { return "an activity of this recording exists" }

// createActivity inserts an activity through meta.Create, with its title and the
// decision about its sport. Otherwise an import that breaks off after the insert
// could only complete them with what the source had said.
func (s *Service) createActivity(ctx context.Context, userID string, data *model.ActivityData, meta ImportMetadata) (*model.Activity, error) {
	var (
		inserted *model.Activity
		sport    database.SportSettlement
	)
	if err := meta.Create(ctx, func(ctx context.Context, tx pgx.Tx) (string, error) {
		// The decision about the sport needs it, and it comes before activities.
		err := database.LockUserTagAutomationLifecycleTx(ctx, tx, userID)
		if err != nil {
			return "", err
		}
		if inserted, err = s.DB.InsertActivityTx(ctx, tx, userID, data); err != nil {
			return "", err
		}
		if err := database.SetImportedTitleTx(ctx, tx, userID, inserted.ID, data.Title); err != nil {
			return "", err
		}
		if d := meta.PlatformSport.decide(nil, data, false); d != nil {
			sport, err = d.applyTx(ctx, tx, s.DB, userID, inserted.ID)
		}
		return inserted.ID, err
	}); err != nil {
		return nil, err
	}
	if err := s.DB.AfterSportSettlement(ctx, sport); err != nil {
		return nil, err
	}
	return inserted, nil
}

// resumeTarget prepares data for the import that activityID still waits for.
func (s *Service) resumeTarget(ctx context.Context, userID string, data *model.ActivityData, activityID string) error {
	target, err := s.pendingTarget(ctx, userID, activityID, data.FileHash)
	if err != nil {
		return err
	}
	// The texts were stored with the activity, and the user may have changed or
	// removed them.
	data.Title, data.Description = "", ""
	subType := textOf(target.SubType)
	if target.SportType != data.SportType || subType != data.SubType {
		data.SportType, data.SubType = target.SportType, subType
		activityutil.RecomputeMovingTimeForSport(data, data.SportType, data.SubType)
	}
	data.IsElectric, data.IsIndoor, data.IsVirtual = target.IsElectric, target.IsIndoor, target.IsVirtual
	return nil
}

// pendingTarget returns the activity if it waits for the file with this hash.
func (s *Service) pendingTarget(ctx context.Context, userID, activityID, hash string) (*model.Activity, error) {
	target, err := s.DB.GetActivity(ctx, activityID)
	if err != nil {
		return nil, err
	}
	if target == nil || target.UserID != userID || textOf(target.ImportPendingHash) != hash || textOf(target.FileHash) != hash {
		return nil, database.ErrRecordingChanged
	}
	return target, nil
}
