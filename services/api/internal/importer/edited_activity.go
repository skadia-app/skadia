package importer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// shownRecording returns what an import may write to a stored activity.
//
// The user can have trimmed or split it. Data of the recording the activity was
// made from is then cut to the same part (activityedit.Narrow). Another
// recording of the same activity, such as the export of a second service, does
// not fit the part exactly: keepsRecording is set, and shown holds only the
// details the import may add (activityedit.WithoutRecording).
//
// Without edits shown is data. data itself always stays complete, because the
// activity stores the points and rows of the whole recording. otherFile tells
// that data comes from another file although its hash does not say so. The
// caller holds the post-process lock, which a trim or split also takes.
func (s *Service) shownRecording(ctx context.Context, stored *model.Activity, data *model.ActivityData, otherFile bool) (shown *model.ActivityData, keepsRecording bool, err error) {
	window, edited, err := database.ActivityEditWindow(ctx, s.DB.Pool, stored.ID, stored.UserID)
	if err != nil || !edited {
		return data, false, err
	}
	resumes := data.FileHash != "" && stored.ImportPendingHash != nil && *stored.ImportPendingHash == data.FileHash
	if otherFile || len(data.Streams) == 0 || !resumes && isDifferentFile(stored, data) {
		return withoutRecording(stored, data), true, nil
	}
	kind, err := s.DB.GetRecordingKind(ctx, stored.ID)
	if err != nil {
		return nil, false, fmt.Errorf("read recording kind: %w", err)
	}
	subType := ""
	if stored.SubType != nil {
		subType = *stored.SubType
	}
	shown, err = activityedit.Narrow(data, window, stored.SportType, subType, kind.Merged)
	if err != nil {
		return nil, false, fmt.Errorf("cut import to the edited activity: %w", err)
	}
	return shown, false, nil
}

// addedRecording is shownRecording for an import that only adds what is missing.
// It also works if the part cannot be cut from data, because the stored edit
// cannot be read or the part has no points there: the recording then stays.
func (s *Service) addedRecording(ctx context.Context, stored *model.Activity, data *model.ActivityData, otherFile bool) (shown *model.ActivityData, keepsRecording bool, err error) {
	shown, keepsRecording, err = s.shownRecording(ctx, stored, data, otherFile)
	if errors.Is(err, editor.ErrInvalidEditWindow) || errors.Is(err, editor.ErrWindowTooFewPoints) {
		slog.Warn("import: recording cannot be cut to the edited activity", "activity_id", stored.ID, "error", err)
		return withoutRecording(stored, data), true, nil
	}
	return shown, keepsRecording, err
}

func withoutRecording(stored *model.Activity, data *model.ActivityData) *model.ActivityData {
	end := stored.StartedAt
	if stored.EndedAt != nil {
		end = *stored.EndedAt
	}
	return activityedit.WithoutRecording(data, stored.StartedAt, end)
}

// anyEdited reports whether the user has trimmed or split one of the activities.
func (s *Service) anyEdited(ctx context.Context, activities ...*model.Activity) (bool, error) {
	for _, a := range activities {
		if edited, err := database.IsWindowEdited(ctx, s.DB.Pool, a.ID); err != nil || edited {
			return edited, err
		}
	}
	return false, nil
}
