package importutil

import (
	"context"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// SaveProfile keeps independent fields usable when a partial export is
// malformed. Only count a profile if all attempted writes succeeded.
func (params ImportParams[S]) SaveProfile(ctx context.Context, result *ImportResult, fields *model.UserProfileImport, birthDate string) {
	values := *fields
	var err error
	if birthDate != "" {
		values.BirthDate, err = time.Parse(time.DateOnly, birthDate)
	}
	if values == (model.UserProfileImport{}) && err == nil {
		return
	}
	if writeErr := params.DB.SetUserProfileFieldsIfNull(ctx, params.UserID, &values); err != nil || writeErr != nil {
		result.Fail(FailedEntryNotSaved, "", "profile 1: database error")
		return
	}
	result.Imported = 1
}

// Only a profile offered in the dialog could have been deselected. A
// missing profile leaves the fallback from recordings enabled.
func (params *ImportParams[S]) checkSkippedProfile(imp DataImporter[S], modules []string) {
	if imp.Name() == "profile" && slices.Contains(modules, "activities") {
		params.SkipRecordingProfile, _, _ = detect(imp, params.Source)
	}
}
